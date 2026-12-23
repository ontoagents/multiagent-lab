package inference

// REQ-670：外部推理后端托管安装——单二进制一键下载（异步＋进度＋pin＋SHA256 校验）＋卸载。
//
// 演进 REQ-450：单二进制形态（官方 release 分平台单资产＋官方校验和清单）代为安装，
// npm/pip 等复杂形态维持引导（managedInstallSpecs 未登记的后端不透出 install 字段）。
// 先例：runtime-manager REQ-146 oxigraph（pin＋GOOS/GOARCH 资产映射＋data/bin 落位）、
// REQ-471 下载进度面。安全口径：HTTPS＋pin 版本＋官方源＋SHA256 校验和强制（上游
// SHA256SUMS 清单逐资产比对，不匹配即弃件）；解包条目单文件大小闸防 zip 炸弹。

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// opencodePinnedVersion 托管安装 pin 的官方 release 版本（2026-12-22 发布；windows zip
// 实下载校验通过：单文件 opencode.exe＋SHA256SUMS 逐资产清单）。
const opencodePinnedVersion = "v2.6.7"

// opencodeReleaseBaseURL 官方 release 下载基址（含 tag）。
const opencodeReleaseBaseURL = "https://github.com/sst/opencode/releases/download/" + opencodePinnedVersion

// opencodeAsset 按 GOOS/GOARCH 映射官方 release 资产名（v2.6.7 实测资产清单；linux 另有
// musl/baseline 变体不做自动选择，老旧 CPU 需 baseline 时手动安装——边界见 01 §3.43）。
func opencodeAsset(goos, goarch string) (string, error) {
	switch {
	case goos == "windows" && goarch == "amd64":
		return "opencode-windows-x64.zip", nil
	case goos == "windows" && goarch == "arm64":
		return "opencode-windows-arm64.zip", nil
	case goos == "linux" && goarch == "amd64":
		return "opencode-linux-x64.tar.gz", nil
	case goos == "linux" && goarch == "arm64":
		return "opencode-linux-arm64.tar.gz", nil
	case goos == "darwin" && goarch == "amd64":
		return "opencode-darwin-x64.zip", nil
	case goos == "darwin" && goarch == "arm64":
		return "opencode-darwin-arm64.zip", nil
	}
	return "", fmt.Errorf("当前平台 %s/%s 无官方预编译产物（可从 https://github.com/sst/opencode/releases 手动下载）", goos, goarch)
}

// InstallSpec 托管安装规格（登记于 managedInstallSpecs 的后端才可一键安装）。
type InstallSpec struct {
	Version      string                                    // pin 版本（tag 形态）
	BaseURL      string                                    // release 资产基址
	Asset        func(goos, goarch string) (string, error) // 平台资产名映射
	ChecksumFile string                                    // 官方校验和清单文件名
	MaxBytes     int64                                     // 单资产大小上限（防失控下载）
	WarmArgs     []string                                  // 装后预热参数（非空时执行一次；防首次探测撞 AV 首扫超时）
}

// managedInstallSpecs 可一键安装后端规格（REQ-670 范围收敛：仅单二进制形态登记）。
var managedInstallSpecs = map[string]InstallSpec{
	"opencode": {
		Version:      opencodePinnedVersion,
		BaseURL:      opencodeReleaseBaseURL,
		Asset:        opencodeAsset,
		ChecksumFile: "SHA256SUMS",
		MaxBytes:     2 << 30,  // 2GiB 闸（实测压缩包 ~130MB）
		WarmArgs:     []string{"--version"}, // 装后预热：大体积新二进制首执行常撞 AV 首扫（实测 273MB + Defender >5s 探测闸），先跑一次把缓存热好
	},
}

// ManagedInstallInfo Status.install 载荷（前端一键安装/进度/卸载消费）。
type ManagedInstallInfo struct {
	Installable bool    `json:"installable"`
	State       string  `json:"state"` // absent|installing|installed|error
	Pinned      string  `json:"pinned,omitempty"` // 将安装的 pin 版本（前端按钮展示）
	Progress    float64 `json:"progress,omitempty"`
	Version     string  `json:"version,omitempty"` // 托管安装版本（标记文件）
	Path        string  `json:"path,omitempty"`
	Error       string  `json:"error,omitempty"`
}

// installRun 一次安装的运行态（Registry.installs 条目；成功后整体删除回落磁盘真值）。
type installRun struct {
	running  bool
	progress float64
	err      string
}

// Install 启动异步托管安装（已有安装进行中报冲突）。返回启动时刻的安装态快照。
func (r *Registry) Install(name string) (*ManagedInstallInfo, error) {
	spec, ok := managedInstallSpecs[name]
	if !ok {
		return nil, fmt.Errorf("后端 %q 不支持托管安装（仅单二进制形态后端支持；其余按安装指引手动安装）", name)
	}
	// 镜像缝（REQ-670）：MANAGED_RELEASE_BASE_URL 指向自托管镜像基址（含 tag 段，SHA256SUMS
	// 与资产同名同布局）——受限网络环境与冒烟夹具共用；未设即官方源。
	if base := os.Getenv("MANAGED_RELEASE_BASE_URL"); base != "" {
		spec.BaseURL = strings.TrimSuffix(base, "/")
	}
	if managedBinDir == "" {
		return nil, fmt.Errorf("托管安装目录未启用")
	}
	r.installMu.Lock()
	if run := r.installRuns[name]; run != nil && run.running {
		r.installMu.Unlock()
		return nil, fmt.Errorf("后端 %q 安装进行中", name)
	}
	r.installRuns[name] = &installRun{running: true}
	r.installMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	go func() {
		defer cancel()
		err := r.installManagedBinary(ctx, name, spec)
		r.installMu.Lock()
		defer r.installMu.Unlock()
		run := r.installRuns[name]
		if run == nil {
			return
		}
		run.running = false
		if err != nil {
			run.err = err.Error()
			return
		}
		delete(r.installRuns, name) // 成功：运行态退场，磁盘真值（标记文件）接管
		r.InvalidateProbe(name)
	}()
	return &ManagedInstallInfo{Installable: true, State: "installing"}, nil
}

// Uninstall 卸载托管安装（删二进制与标记；安装进行中拒绝）。
func (r *Registry) Uninstall(name string) error {
	if _, ok := managedInstallSpecs[name]; !ok {
		return fmt.Errorf("后端 %q 非托管安装后端", name)
	}
	r.installMu.Lock()
	if run := r.installRuns[name]; run != nil && run.running {
		r.installMu.Unlock()
		return fmt.Errorf("后端 %q 安装进行中，稍后再试", name)
	}
	delete(r.installRuns, name)
	r.installMu.Unlock()
	if managedBinDir == "" {
		return nil
	}
	for _, f := range []string{managedBinaryName(name), name + ".managed.json"} {
		if err := os.Remove(filepath.Join(managedBinDir, f)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除 %s: %w", f, err)
		}
	}
	r.InvalidateProbe(name)
	return nil
}

// installInfo 后端安装态（List 与安装端点共用）：运行态优先于磁盘真值；
// 失败态覆盖展示（升级失败保留旧版本可用——替换只在最终落位一步发生）。
func (r *Registry) installInfo(name string) *ManagedInstallInfo {
	if _, ok := managedInstallSpecs[name]; !ok {
		return nil // 不可安装后端零字段（REQ-450 引导照旧）
	}
	info := &ManagedInstallInfo{Installable: true, State: "absent", Pinned: managedInstallSpecs[name].Version}
	if p := managedBinaryPath(name); p != "" {
		info.State, info.Path, info.Version = "installed", p, readManagedMarker(name)
	}
	r.installMu.Lock()
	run := r.installRuns[name]
	r.installMu.Unlock()
	if run != nil && run.running {
		return &ManagedInstallInfo{Installable: true, State: "installing", Pinned: managedInstallSpecs[name].Version, Progress: run.progress}
	}
	if run != nil && run.err != "" {
		info.State, info.Error = "error", run.err
	}
	return info
}

// managedBinaryName 托管二进制落盘名（<backend>.exe on windows）。
func managedBinaryName(backend string) string { return backend + exeSuffix() }

// readManagedMarker 读安装标记版本（缺失/损坏返回空串）。
func readManagedMarker(backend string) string {
	raw, err := os.ReadFile(filepath.Join(managedBinDir, backend+".managed.json"))
	if err != nil {
		return ""
	}
	var m managedMarker
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	return m.Version
}

// managedMarker 安装标记文件内容（<name>.managed.json，重启后版本事实源）。
type managedMarker struct {
	Backend     string    `json:"backend"`
	Version     string    `json:"version"`
	InstalledAt time.Time `json:"installed_at"`
}

// installManagedBinary 同步执行一次托管安装（下载→校验→解包→落位→标记）。
// 由 Install 的 goroutine 调用；测试可直调用同步断言。
func (r *Registry) installManagedBinary(ctx context.Context, name string, spec InstallSpec) error {
	setProgress := func(p float64) {
		r.installMu.Lock()
		if run := r.installRuns[name]; run != nil && run.running {
			run.progress = p
		}
		r.installMu.Unlock()
	}
	if err := os.MkdirAll(managedBinDir, 0o755); err != nil {
		return fmt.Errorf("创建托管目录: %w", err)
	}
	asset, err := spec.Asset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	// 校验和先行（小文件，60s 上限）：官方 SHA256SUMS 清单取本资产行
	var sums []byte
	if err := httpRetry(ctx, 3, func() error {
		var e error
		sums, e = httpGetBytes(ctx, spec.BaseURL+"/"+spec.ChecksumFile, 60*time.Second, 1<<20)
		return e
	}); err != nil {
		return fmt.Errorf("获取校验和清单: %w", err)
	}
	expect, err := checksumLine(sums, asset)
	if err != nil {
		return err
	}
	// 流式下载到临时件（边下边算 SHA256；进度节流回写运行态；有界重试抗瞬时网络故障）
	tmpPath := filepath.Join(managedBinDir, "."+name+".downloading")
	defer os.Remove(tmpPath) // 成功路径已改名此删空转；失败路径清场
	if err := httpRetry(ctx, 3, func() error {
		_, e := httpDownload(ctx, spec.BaseURL+"/"+asset, tmpPath, spec.MaxBytes, setProgress)
		return e
	}); err != nil {
		return fmt.Errorf("下载 %s: %w", asset, err)
	}
	if err := verifyFileChecksum(tmpPath, expect); err != nil {
		return fmt.Errorf("校验失败 %s: %w（已弃件）", asset, err)
	}
	// 解包取目标单文件 → 安装中转件
	installingPath := filepath.Join(managedBinDir, "."+name+".installing")
	defer os.Remove(installingPath)
	if err := extractBinary(tmpPath, asset, installingPath); err != nil {
		return fmt.Errorf("解包 %s: %w", asset, err)
	}
	// 落位（Windows 下目标件正被运行会占用——如实报「先停用后端再重装/升级」）
	finalPath := filepath.Join(managedBinDir, managedBinaryName(name))
	if err := os.Rename(installingPath, finalPath); err != nil {
		return fmt.Errorf("落位 %s 失败（若正被运行占用请先停用该后端的会话）: %w", managedBinaryName(name), err)
	}
	marker, _ := json.Marshal(managedMarker{Backend: name, Version: spec.Version, InstalledAt: time.Now()})
	if err := os.WriteFile(filepath.Join(managedBinDir, name+".managed.json"), marker, 0o644); err != nil {
		return fmt.Errorf("写安装标记: %w", err)
	}
	if len(spec.WarmArgs) > 0 {
		warmBinary(finalPath, spec.WarmArgs) // 预热失败不阻断安装（首次探测再试一次即可）
	}
	setProgress(100)
	return nil
}

// warmBinary 装后预热：执行一次（20s 上限，输出弃置）——大体积新二进制首次执行常被
// AV 全量扫描拖过探测 5s 闸（req670 冒烟实证），装后先热可让首个 reprobe 即命中可用。
func warmBinary(path string, args []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	_ = cmd.Run()
}

// releaseHTTPClient release 资产专用客户端：握手/响应头限时（默认传输栈同款代理语义保留）；
// 响应头 30s——透明中间盒拦截时通常秒级给出畸形应答，快失败交给上层重试。
var releaseHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
}

// httpRetry 有界重试（幂等 GET；REQ-433 DoWithRetry 先例）——本机网络对 release CDN 存在
// 间歇性拦截/抖动（req670 真机实证：首轮成功、次轮 "server gave HTTP response to HTTPS client"），
// 3 次＋短退避把瞬时故障与确定失败（校验不匹配等）区分开。
func httpRetry(ctx context.Context, attempts int, fn func() error) error {
	var last error
	for i := 0; i < attempts; i++ {
		if err := fn(); err == nil {
			return nil
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(time.Duration(2*(i+1)) * time.Second):
		}
	}
	return last
}

// httpGetBytes 小文件 GET（校验和清单用）：限时＋限尺，超限即断。
func httpGetBytes(ctx context.Context, url string, timeout time.Duration, maxBytes int64) ([]byte, error) {
	gctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(gctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := releaseHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBytes))
}

// checksumLine 校验和清单取资产行（sha256sum 形态：<hex>  <name>）。
func checksumLine(sums []byte, asset string) (string, error) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			if len(fields[0]) != 64 {
				return "", fmt.Errorf("清单行哈希长度异常: %q", fields[0])
			}
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("校验和清单中无 %q 条目", asset)
}

// httpDownload 流式下载（进度回调按已读比例节流触发；总量未知时按 5MiB 步进推进假进度）。
func httpDownload(ctx context.Context, url, dst string, maxBytes int64, progress func(float64)) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := releaseHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	total := resp.ContentLength
	step := int64(0)
	f, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	hash := sha256.New()
	buf := make([]byte, 256*1024)
	var read int64
	lastPct := float64(-1)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			read += int64(n)
			if maxBytes > 0 && read > maxBytes {
				return read, fmt.Errorf("超过大小上限 %d", maxBytes)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return read, werr
			}
			if _, werr := hash.Write(buf[:n]); werr != nil {
				return read, werr
			}
			if progress != nil {
				var pct float64
				if total > 0 {
					pct = float64(read) / float64(total) * 99 // 100 留给落位完成
				} else {
					step += int64(n)
					if step >= 5<<20 {
						step = 0
						pct = -2 // 无总量：仅触发前端进行中态，不复写数值
					}
				}
				if pct >= 0 && pct-lastPct >= 1 {
					lastPct = pct
					progress(pct)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return read, rerr
		}
	}
	return read, nil
}

// verifyFileChecksum 落盘文件 SHA256 比对（大小写不敏感，清单行已归一小写）。
func verifyFileChecksum(path, expect string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != expect {
		return fmt.Errorf("sha256 不匹配（期望 %s… 得到 %s…）", expect[:12], got[:12])
	}
	return nil
}

// extractBinary 从发行包提取目标单文件到 dst（zip/tar.gz 按 asset 后缀分派）。
// 包内布局不硬编码——遍历找基名匹配的常规文件（windows 包内 opencode.exe、linux/darwin
// 包内 opencode；官方各平台包均单文件形态，实测 v2.6.7 windows zip）；条目 1GiB 大小闸防炸弹。
func extractBinary(archivePath, asset, dst string) error {
	const maxEntryBytes = int64(1) << 30
	switch {
	case strings.HasSuffix(asset, ".zip"):
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer zr.Close()
		for _, e := range zr.File {
			if e.FileInfo().IsDir() || filepath.Base(e.Name) != managedBinaryBase() {
				continue
			}
			if e.UncompressedSize64 > uint64(maxEntryBytes) {
				return fmt.Errorf("条目 %s 超大小上限", e.Name)
			}
			rc, err := e.Open()
			if err != nil {
				return err
			}
			return writeBinaryFile(rc, dst, maxEntryBytes)
		}
		return fmt.Errorf("包内无 %s", managedBinaryBase())
	case strings.HasSuffix(asset, ".tar.gz"), strings.HasSuffix(asset, ".tgz"):
		f, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != managedBinaryBase() {
				continue
			}
			return writeBinaryFile(tr, dst, maxEntryBytes)
		}
		return fmt.Errorf("包内无 %s", managedBinaryBase())
	}
	return fmt.Errorf("不支持的包形态: %s", asset)
}

// managedBinaryBase 包内目标可执行基名（opencode.exe on windows / opencode 其余平台）。
func managedBinaryBase() string { return "opencode" + exeSuffix() }

// writeBinaryFile 提取件落盘（unix 补可执行位；超限即断防炸弹）。
func writeBinaryFile(r io.Reader, dst string, maxBytes int64) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(r, maxBytes+1))
	if err != nil {
		return err
	}
	if n > maxBytes {
		return fmt.Errorf("条目超大小上限 %d", maxBytes)
	}
	return nil
}
