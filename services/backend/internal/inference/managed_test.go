package inference

// REQ-670：托管安装单测——探测序（托管优先→PATH 兜底三处口径）、安装流（下载→校验→
// 解包→落位→标记，httptest 假 release）、校验失败弃件、安装态机、卸载。

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// withManagedDir 临时托管目录注入（包级变量存取，t.Cleanup 恢复）。
func withManagedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := managedBinDir
	managedBinDir = dir
	t.Cleanup(func() { managedBinDir = prev })
	return dir
}

func mustWriteFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
}

// stubPathEntry 将 name 经临时目录挂上 PATH（正文原样落盘；unix 加执行位，Windows 靠
// PATHEXT 命中——桩只做 LookPath 命中断言，不被执行）。
func stubPathEntry(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, name+exeSuffix()), []byte("stub"))
	t.Setenv("PATH", dir)
}

// fakeReleaseArchive 造假发行包（单文件条目=managedBinaryBase），kind 为包形态后缀。
func fakeReleaseArchive(t *testing.T, kind string) []byte {
	t.Helper()
	content := []byte("#!/bin/sh\necho fake\n")
	base := managedBinaryBase()
	var buf bytes.Buffer
	switch kind {
	case ".zip":
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("sub/" + base) // 带子目录：验证遍历找件不硬编码布局
		if err != nil {
			t.Fatal(err)
		}
		w.Write(content)
		zw.Close()
	case ".tar.gz":
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: base, Mode: 0o755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		tw.Write(content)
		tw.Close()
		gz.Close()
	default:
		t.Fatalf("未知包形态 %q", kind)
	}
	return buf.Bytes()
}

// mustAsset 本平台官方资产名（映射表全平台覆盖，失败即测试环境异常）。
func mustAsset(t *testing.T) string {
	t.Helper()
	a, err := opencodeAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatalf("平台资产映射失败: %v", err)
	}
	return a
}

// newFakeReleaseServer 假 release 站：/SHA256SUMS（含干扰行）+ /<asset>。
func newFakeReleaseServer(t *testing.T, kind string) *httptest.Server {
	t.Helper()
	archive := fakeReleaseArchive(t, kind)
	asset := mustAsset(t)
	sum := sha256.Sum256(archive)
	sums := fmt.Sprintf("%s  opencode-other-asset.zip\n%s  %s\n", hex.EncodeToString(sum[:12])+"0000000000000000000000000000000000000000", hex.EncodeToString(sum[:]), asset)
	mux := http.NewServeMux()
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(sums)) })
	mux.HandleFunc("/"+asset, func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func fakeSpec(baseURL string) InstallSpec {
	return InstallSpec{Version: "v9.9.9-test", BaseURL: baseURL, Asset: opencodeAsset, ChecksumFile: "SHA256SUMS", MaxBytes: 1 << 20}
}

func TestManagedProbePriority(t *testing.T) {
	dir := withManagedDir(t)
	// PATH 桩与托管件同名不同内容——探测序断言只看解析路径，不执行
	stubPathEntry(t, "opencode")
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skipf("PATH 桩未被 LookPath 命中（平台 PATHEXT 差异）: %v", err)
	}
	ca := &cliAdapter{name: "opencode", bin: []string{"opencode"}}

	// 无托管件：PATH 兜底
	p, err := ca.resolveBinary()
	if err != nil || filepath.Base(p) == "" {
		t.Fatalf("PATH 兜底失败: %v (%q)", err, p)
	}

	// 有托管件：托管优先
	managedPath := filepath.Join(dir, managedBinaryName("opencode"))
	mustWriteFile(t, managedPath, []byte("managed"))
	got, err := ca.resolveBinary()
	if err != nil {
		t.Fatalf("托管解析失败: %v", err)
	}
	if got != managedPath {
		t.Fatalf("托管优先未生效: 得到 %q 期望 %q", got, managedPath)
	}

	// 三处口径同源：LookPath（PathProber）与 Probe 解析同一函数
	if lp, err := ca.LookPath(); err != nil || lp != managedPath {
		t.Fatalf("LookPath 口径不一致: %v (%q)", err, lp)
	}
}

func TestInstallFlowEndToEnd(t *testing.T) {
	dir := withManagedDir(t)
	kind := ".zip"
	if runtime.GOOS == "linux" {
		kind = ".tar.gz" // 双形态各自至少一次真解包（其余平台由 TestExtractBinaryKinds 补齐）
	}
	srv := newFakeReleaseServer(t, kind)
	r := NewRegistry()
	if err := r.installManagedBinary(t.Context(), "opencode", fakeSpec(srv.URL)); err != nil {
		t.Fatalf("安装流失败: %v", err)
	}
	// 落位＋标记
	binPath := filepath.Join(dir, managedBinaryName("opencode"))
	if st, err := os.Stat(binPath); err != nil || st.IsDir() {
		t.Fatalf("二进制未落位: %v", err)
	}
	if v := readManagedMarker("opencode"); v != "v9.9.9-test" {
		t.Fatalf("标记版本异常: %q", v)
	}
	// 安装态=installed 且探测缓存失效后可用
	info := r.installInfo("opencode")
	if info.State != "installed" || info.Version != "v9.9.9-test" || info.Path != binPath {
		t.Fatalf("installed 态异常: %+v", info)
	}
	// 临时件已清场
	for _, tmp := range []string{".opencode.downloading", ".opencode.installing"} {
		if _, err := os.Stat(filepath.Join(dir, tmp)); !os.IsNotExist(err) {
			t.Fatalf("临时件残留: %s", tmp)
		}
	}
	// 升级重装（同 spec 再跑一次成功路径）
	if err := r.installManagedBinary(t.Context(), "opencode", fakeSpec(srv.URL)); err != nil {
		t.Fatalf("重装失败: %v", err)
	}
	// 卸载：二进制与标记删除、态回 absent
	if err := r.Uninstall("opencode"); err != nil {
		t.Fatalf("卸载失败: %v", err)
	}
	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Fatal("卸载后二进制残留")
	}
	if r.installInfo("opencode").State != "absent" {
		t.Fatal("卸载后态未回 absent")
	}
}

func TestInstallChecksumMismatch(t *testing.T) {
	dir := withManagedDir(t)
	archive := fakeReleaseArchive(t, ".zip")
	wrongSums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(make([]byte, 32)), mustAsset(t)) // 64 位合法 hex 但值错误
	mux := http.NewServeMux()
	mux.HandleFunc("/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(wrongSums)) })
	mux.HandleFunc("/"+mustAsset(t), func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	r := NewRegistry()
	err := r.installManagedBinary(t.Context(), "opencode", fakeSpec(srv.URL))
	if err == nil || !strings.Contains(err.Error(), "校验失败") {
		t.Fatalf("校验失败未拦截: %v", err)
	}
	// 弃件：二进制与临时件不残留
	for _, f := range []string{managedBinaryName("opencode"), ".opencode.downloading", ".opencode.installing"} {
		if _, serr := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(serr) {
			t.Fatalf("弃件后残留: %s", f)
		}
	}
}

func TestExtractBinaryKinds(t *testing.T) {
	dir := withManagedDir(t)
	for _, kind := range []string{".zip", ".tar.gz"} {
		archive := fakeReleaseArchive(t, kind)
		asset := "pkg" + kind // extractBinary 按资产名后缀分派解包器
		src := filepath.Join(dir, asset)
		mustWriteFile(t, src, archive)
		dst := filepath.Join(dir, "out"+kind)
		if err := extractBinary(src, asset, dst); err != nil {
			t.Fatalf("解包 %s 失败: %v", kind, err)
		}
		if st, err := os.Stat(dst); err != nil || st.Size() == 0 {
			t.Fatalf("解包产物缺失 %s: %v", kind, err)
		}
	}
}

func TestInstallInfoStates(t *testing.T) {
	withManagedDir(t)
	r := NewRegistry()
	if info := r.installInfo("claude-code"); info != nil {
		t.Fatal("不可安装后端不应透出 install 字段")
	}
	// absent → installing（运行态注入）→ error（带保底版本）→ installed（磁盘真值）
	if got := r.installInfo("opencode").State; got != "absent" {
		t.Fatalf("初始态异常: %q", got)
	}
	r.installMu.Lock()
	r.installRuns["opencode"] = &installRun{running: true, progress: 42}
	r.installMu.Unlock()
	info := r.installInfo("opencode")
	if info.State != "installing" || info.Progress != 42 {
		t.Fatalf("installing 态异常: %+v", info)
	}
	r.installMu.Lock()
	r.installRuns["opencode"] = &installRun{err: "校验失败"}
	r.installMu.Unlock()
	if info := r.installInfo("opencode"); info.State != "error" || info.Error == "" {
		t.Fatalf("error 态异常: %+v", info)
	}
	mustWriteFile(t, filepath.Join(managedBinDir, managedBinaryName("opencode")), []byte("x"))
	mustWriteFile(t, filepath.Join(managedBinDir, "opencode.managed.json"),
		[]byte(`{"backend":"opencode","version":"v1.2.3","installed_at":"2026-12-23T00:00:00Z"}`))
	r.installMu.Lock()
	delete(r.installRuns, "opencode")
	r.installMu.Unlock()
	if info := r.installInfo("opencode"); info.State != "installed" || info.Version != "v1.2.3" {
		t.Fatalf("installed 态异常: %+v", info)
	}
}
