package tool

// REQ-202/M38 Harness 执行面：文件原语工具（grep/glob/read_file/write_file 泛化）。
// 安全边界（REQ-114 绑定即授权口径的延伸）：全部操作以 DirToolDeps.Root 为唯一根，
// 路径经 fsutil.SafeJoin 约束（拒绝绝对路径/.. 与符号链接逃逸）；根由装配期解析
// （项目会话=项目文件根；非项目会话=agent.work_dir，未配置则工具不装配）。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
)

// grep/glob 走查上限（防大目录拖垮；如实截断并在结果中标注）。
// REQ-629-178f/M437：grep 命中 50→250、glob 路径 200→1000、grep 追加跳过 dist——
// 仓库级检索可用性对齐（123 号 §1.1「grep ≤300 文件/50 命中」缺口）。
const (
	grepMaxFiles    = 300
	grepMaxHits     = 250
	grepMaxFileLen  = 1 << 20 // 1MB 以上文件跳过
	globMaxPaths    = 1000
	writeFileMaxLen = 1 << 20 // 1MB

	// REQ-629-178f/M437：read_file 分页上限——单次 ≤2000 行且 ≤51200 字节（dsh read 同口径），
	// 尾部给「已显示 a-b 行/共 N 行；用 offset 续读」。
	readMaxLines = 2000
	readMaxBytes = 51200
)

// DirToolDeps 目录原语工具依赖：Root 为唯一授权根（绝对路径，装配期已归一校验）。
type DirToolDeps struct {
	Root string
}

type grepIn struct {
	Pattern string `json:"pattern" jsonschema:"required"`
	Glob    string `json:"glob,omitempty"`
}

type grepOut struct {
	Error   string `json:"error,omitempty"` // 业务错误回执（参数/路径越界/IO——文本回喂模型，不炸 run）
	Hits      []string `json:"hits"`
	Truncated bool     `json:"truncated"`
}

// NewGrepTool 只读内容检索：在授权根内按正则/字面量搜文件内容，返回 file:line:text 命中。
func NewGrepTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("grep",
		"在授权目录内按正则（或字面量）搜索文件内容，返回 file:line:text 命中列表（最多 250 条；自动跳过 .git/node_modules/dist）。用于定位代码/文档中的关键词。",
		func(_ context.Context, in grepIn) (*grepOut, error) {
			pat := strings.TrimSpace(in.Pattern)
			if pat == "" {
				return &grepOut{Error: "pattern 不能为空"}, nil
			}
			re, err := regexp.Compile(pat)
			if err != nil { // 正则非法降级为字面量包含（诚实容错）
				re = regexp.MustCompile(regexp.QuoteMeta(pat))
			}
			skip := regexp.MustCompile(`(^|/)\.git(/|$)`)
			var hits []string
			truncated := false
			files := 0
			_ = filepath.WalkDir(deps.Root, func(path string, d os.DirEntry, err error) error {
				if err != nil || d == nil {
					return nil
				}
				if d.IsDir() {
					if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "dist" {
						return filepath.SkipDir
					}
					return nil
				}
				if skip.MatchString(path) {
					return nil
				}
				if in.Glob != "" {
					if ok, gerr := filepath.Match(in.Glob, d.Name()); gerr != nil || !ok {
						return nil
					}
				}
				info, ierr := d.Info()
				if ierr != nil || info.Size() > grepMaxFileLen {
					return nil
				}
				files++
				if files > grepMaxFiles {
					truncated = true
					return filepath.SkipAll
				}
				b, rerr := os.ReadFile(path)
				if rerr != nil || !isTextual(b) {
					return nil
				}
				for i, line := range strings.Split(string(b), "\n") {
					if re.MatchString(line) {
						if len(hits) >= grepMaxHits {
							truncated = true
							return filepath.SkipAll
						}
						rel, _ := filepath.Rel(deps.Root, path)
						// 路径分隔符归一为 /（与 glob/read_file/write_file/edit_file/delete_file 同口径——
						// REQ-668 轮顺修：grep 此前是六个文件原语里唯一回 Windows 反斜杠的，回喂模型的
						// 路径与兄弟工具不一致，TestGrepTool 在 Windows 恒红）
						hits = append(hits, fmt.Sprintf("%s:%d:%s", filepath.ToSlash(rel), i+1, strings.TrimSpace(line)))
					}
				}
				return nil
			})
			if hits == nil {
				hits = []string{}
			}
			return &grepOut{Hits: hits, Truncated: truncated}, nil
		})
}

type globIn struct {
	Pattern string `json:"pattern" jsonschema:"required"`
}

type globOut struct {
	Error   string `json:"error,omitempty"` // 业务错误回执（参数/路径越界/IO——文本回喂模型，不炸 run）
	Paths     []string `json:"paths"`
	Truncated bool     `json:"truncated"`
}

// NewGlobTool 只读路径匹配：在授权根内按 glob 模式（如 "**/*.go" 的目录递归形态）列文件相对路径。
func NewGlobTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("glob",
		"在授权目录内按模式匹配文件路径（如 *.go、data/*.json、**/*.md 递归），返回相对路径列表（最多 1000 条）。用于发现文件。",
		func(_ context.Context, in globIn) (*globOut, error) {
			pat := strings.TrimSpace(in.Pattern)
			if pat == "" || strings.Contains(pat, "..") {
				return &globOut{Error: fmt.Sprintf("pattern 不合法: %q", in.Pattern)}, nil
			}
			recursive := strings.HasPrefix(pat, "**/")
			base := filepath.Join(deps.Root, filepath.FromSlash(strings.TrimPrefix(pat, "**/")))
			var hits []string
			truncated := false
			if recursive { // **/：全根递归按尾段匹配
				_, tail := filepath.Split(pat)
				_ = filepath.WalkDir(deps.Root, func(path string, d os.DirEntry, err error) error {
					if err != nil || d == nil || d.IsDir() {
						return nil
					}
					if ok, merr := filepath.Match(tail, d.Name()); merr != nil || !ok {
						return nil
					}
					if len(hits) >= globMaxPaths {
						truncated = true
						return filepath.SkipAll
					}
					rel, _ := filepath.Rel(deps.Root, path)
					hits = append(hits, filepath.ToSlash(rel))
					return nil
				})
			} else {
				matches, merr := filepath.Glob(base)
				if merr != nil {
					return &globOut{Error: fmt.Sprintf("pattern 不合法: %v", merr)}, nil
				}
				sort.Strings(matches)
				for _, m := range matches {
					if info, ierr := os.Stat(m); ierr != nil || info.IsDir() {
						continue
					}
					if len(hits) >= globMaxPaths {
						truncated = true
						break
					}
					rel, _ := filepath.Rel(deps.Root, m)
					hits = append(hits, filepath.ToSlash(rel))
				}
			}
			if hits == nil {
				hits = []string{}
			}
			return &globOut{Paths: hits, Truncated: truncated}, nil
		})
}

type writeFileIn struct {
	Path    string `json:"path" jsonschema:"required"`
	Content string `json:"content" jsonschema:"required"`
	Append  bool   `json:"append,omitempty"`
}

type writeFileOut struct {
	Error   string `json:"error,omitempty"` // 业务错误回执（参数/路径越界/IO——文本回喂模型，不炸 run）
	Path   string `json:"path"`
	Bytes  int    `json:"bytes"`
	Append bool   `json:"append"`
}

// NewWriteFileTool 写文件：在授权根内创建/覆写/追加，SafeJoin 防越界，上限 1MB。
func NewWriteFileTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("write_file",
		"在授权目录内写入文本文件（默认覆盖同名；append=true 追加）。路径为目录内相对路径，禁止越界。",
		func(_ context.Context, in writeFileIn) (*writeFileOut, error) {
			rel := strings.TrimSpace(in.Path)
			if rel == "" || strings.Contains(rel, "..") {
				return &writeFileOut{Error: fmt.Sprintf("path 不合法: %q", in.Path)}, nil
			}
			if len([]rune(in.Content)) > writeFileMaxLen {
				return &writeFileOut{Error: fmt.Sprintf("内容超过 1MB 上限（%d 字符）", len([]rune(in.Content)))}, nil
			}
			full, err := safeWritePath(deps.Root, rel)
			if err != nil {
				return &writeFileOut{Error: fmt.Sprintf("路径越界: %v", err)}, nil
			}
			flag := os.O_CREATE | os.O_WRONLY
			if in.Append {
				flag |= os.O_APPEND
			} else {
				flag |= os.O_TRUNC
			}
			f, err := os.OpenFile(full, flag, 0o644)
			if err != nil {
				return &writeFileOut{Error: err.Error()}, nil
			}
			defer f.Close()
			n, err := f.WriteString(in.Content)
			if err != nil {
				return &writeFileOut{Error: err.Error()}, nil
			}
			relOut, _ := filepath.Rel(deps.Root, full)
			return &writeFileOut{Path: filepath.ToSlash(relOut), Bytes: n, Append: in.Append}, nil
		})
}

// readFileIn/readFileOut 读文件入出参（projectfiles.go 定义；REQ-629-178f 增分页字段——
// offset=起始行〔1 基，0/缺省=从头〕，limit=行数〔缺省/上限 2000〕）。
// 字段在 projectfiles.go（两形态工具共用）。

// readPage 单页读取结果（分页原语，dir/project 两形态 read_file 共用）。
type readPage struct {
	Content    string
	StartLine  int
	Lines      int
	TotalLines int
	Truncated  bool // 还有后续行
	BytesCut   bool // 单页字节上限截断（超长行场景）
}

// paginateRead REQ-629-178f/M437：行区间分页——offset〔1 基起始行；0/缺省=从头〕起最多
// readMaxLines 行且 ≤readMaxBytes 字节；内容尾部附续读提示（模型可见）。全文件 ≤ 上限时
// 行为与旧整读一致。
func paginateRead(b []byte, offset, limit int) readPage {
	if limit <= 0 || limit > readMaxLines {
		limit = readMaxLines
	}
	if offset < 0 {
		offset = 0
	}
	lines := strings.Split(string(b), "\n")
	total := len(lines)
	// 去掉末尾空行伪行（尾换行产生的 "" 不计入总行数语义）
	if total > 0 && lines[total-1] == "" {
		lines = lines[:total-1]
		total--
	}
	start := 0
	if offset > 0 {
		start = offset - 1 // 1 基→0 基内部
	}
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	sel := lines[start:end]
	truncated := end < total
	var cut bool
	var sb strings.Builder
	for i, ln := range sel {
		if sb.Len()+len(ln)+1 > readMaxBytes {
			sel = sel[:i]
			truncated = true
			cut = true
			end = start + i
			break
		}
		sb.WriteString(ln)
		sb.WriteString("\n")
	}
	content := sb.String()
	if content != "" {
		if truncated {
			content += fmt.Sprintf("\n(已显示第 %d-%d 行，共 %d 行；用 offset=%d 续读)", start+1, end, total, end+1)
		} else if start > 0 {
			content += fmt.Sprintf("\n(显示第 %d-%d 行，共 %d 行)", start+1, end, total)
		}
	}
	return readPage{Content: content, StartLine: start + 1, Lines: len(sel), TotalLines: total, Truncated: truncated, BytesCut: cut}
}

// NewDirReadFileTool 读文件（work_dir 泛化形态，无项目文件登记依赖）：授权根内 SafeJoin 读取。
// REQ-629-178f/M437：支持 offset/limit 行分页（单次 ≤2000 行且 ≤51200 字节+续读提示）。
func NewDirReadFileTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("read_file",
		"读取授权目录内的文本文件（相对路径）。大文件自动分页：单次最多 2000 行/50KB，尾部提示用 offset 续读；配合 grep/glob 先定位再精读。",
		func(_ context.Context, in readFileIn) (*readFileOut, error) {
			rel := strings.TrimSpace(in.Path)
			if rel == "" || strings.Contains(rel, "..") {
				return &readFileOut{Error: fmt.Sprintf("path 不合法: %q", in.Path)}, nil
			}
			full, err := fsutil.SafeJoin(deps.Root, filepath.FromSlash(rel))
			if err != nil {
				return &readFileOut{Error: fmt.Sprintf("路径越界: %v", err)}, nil
			}
			b, rerr := os.ReadFile(full)
			if rerr != nil {
				return &readFileOut{Error: rerr.Error()}, nil
			}
			if len(b) > grepMaxFileLen {
				b = b[:grepMaxFileLen]
			}
			relOut, _ := filepath.Rel(deps.Root, full)
			pg := paginateRead(b, in.Offset, in.Limit)
			return &readFileOut{
				Path: filepath.ToSlash(relOut), Content: pg.Content,
				StartLine: pg.StartLine, Lines: pg.Lines, TotalLines: pg.TotalLines, Truncated: pg.Truncated,
			}, nil
		})
}

// ---- edit_file（REQ-629-178f/M437①：字面精确编辑原语） ----

type editFileIn struct {
	Path       string `json:"path" jsonschema:"required"`
	OldString  string `json:"old_string" jsonschema:"required"`
	NewString  string `json:"new_string" jsonschema:"required"`
	ReplaceAll bool   `json:"replace_all,omitempty"`
}

type editFileOut struct {
	Error    string   `json:"error,omitempty"` // 业务错误回执（未命中/多命中/越界/IO——文本回喂模型，不炸 run）
	Path     string   `json:"path,omitempty"`
	Replaced int      `json:"replaced,omitempty"`
	LineHint []string `json:"line_hint,omitempty"` // 多命中时的命中行号列表（最多 10 条）
}

// NewEditFileTool 编辑文件：字面精确替换，默认要求唯一匹配（多命中回执命中行号且零写入；
// replace_all=true 全部替换）。治「无编辑工具只能整文件 write_file 重写」（123 号 §1.1）。
func NewEditFileTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("edit_file",
		"在授权目录内精确编辑既有文本文件：old_string 字面精确匹配，默认必须唯一（多处命中会报错并列出命中行号，可用 replace_all=true 全部替换）。路径为目录内相对路径。适合小步修改；新建文件用 write_file。",
		func(_ context.Context, in editFileIn) (*editFileOut, error) {
			rel := strings.TrimSpace(in.Path)
			if rel == "" || strings.Contains(rel, "..") {
				return &editFileOut{Error: fmt.Sprintf("path 不合法: %q", in.Path)}, nil
			}
			if in.OldString == "" {
				return &editFileOut{Error: "old_string 不能为空（清空内容请用 write_file 覆写）"}, nil
			}
			if in.OldString == in.NewString {
				return &editFileOut{Error: "old_string 与 new_string 相同，无需编辑"}, nil
			}
			full, err := fsutil.SafeJoin(deps.Root, filepath.FromSlash(rel))
			if err != nil {
				return &editFileOut{Error: fmt.Sprintf("路径越界: %v", err)}, nil
			}
			b, rerr := os.ReadFile(full)
			if rerr != nil {
				if os.IsNotExist(rerr) {
					return &editFileOut{Error: "文件不存在——edit_file 只修改既有文件，新建请用 write_file"}, nil
				}
				return &editFileOut{Error: rerr.Error()}, nil
			}
			if len(b) > grepMaxFileLen {
				return &editFileOut{Error: fmt.Sprintf("文件过大（>%d 字节），edit_file 不支持；请用 write_file 分段处理", grepMaxFileLen)}, nil
			}
			content := string(b)
			count := strings.Count(content, in.OldString)
			if count == 0 {
				return &editFileOut{Error: "old_string 未命中——请先 read_file 确认精确内容（含空白/缩进/换行）后重试"}, nil
			}
			if count > 1 && !in.ReplaceAll {
				var hint []string
				off := 0
				for i := 0; i < count && len(hint) < 10; i++ {
					idx := strings.Index(content[off:], in.OldString)
					if idx < 0 {
						break
					}
					abs := off + idx
					hint = append(hint, fmt.Sprintf("第 %d 行", 1+strings.Count(content[:abs], "\n")))
					off = abs + len(in.OldString)
				}
				return &editFileOut{
					Error:    fmt.Sprintf("old_string 命中 %d 处（未写入）——缩小上下文保证唯一，或传 replace_all=true 全部替换", count),
					LineHint: hint,
				}, nil
			}
			n := count
			if !in.ReplaceAll {
				n = 1
			}
			updated := strings.Replace(content, in.OldString, in.NewString, func() int {
				if in.ReplaceAll {
					return -1
				}
				return 1
			}())
			if len([]rune(updated)) > writeFileMaxLen {
				return &editFileOut{Error: "编辑后内容超过 1MB 上限，未写入"}, nil
			}
			writePath, werr := safeWritePath(deps.Root, rel) // 已存在文件：目录必在，SafeJoin 语义等价
			if werr != nil {
				return &editFileOut{Error: fmt.Sprintf("路径越界: %v", werr)}, nil
			}
			if werr := os.WriteFile(writePath, []byte(updated), 0o644); werr != nil {
				return &editFileOut{Error: werr.Error()}, nil
			}
			relOut, _ := filepath.Rel(deps.Root, writePath)
			return &editFileOut{Path: filepath.ToSlash(relOut), Replaced: n}, nil
		})
}

// ---- delete_file（REQ-666-9ef5/M476-9ef5：删除原语——授权根不可逆变更面的收口） ----

type deleteFileIn struct {
	Path      string `json:"path" jsonschema_description:"授权根内相对路径（文件或目录；非空目录须 recursive=true）"`
	Recursive bool   `json:"recursive,omitempty" jsonschema_description:"目录递归删除（含全部内容，不可恢复）；文件与空目录无需此参"`
}
type deleteFileOut struct {
	Deleted   bool   `json:"deleted"`
	Path      string `json:"path,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
	Error     string `json:"error,omitempty"`
}

// NewDeleteFileTool 删除授权根内的文件/目录：词法约束（相对/无 ..）→ SafeJoin → 符号链接逃逸校验，
// 与读/写原语同根同口径。装配闸在 assembler：生效审批档 danger/all 才装配（删除作为显式授权能力），
// danger 档逐调用审批（危险清单成员）、豁免清单可免审——本工具不做二次审批判定。
func NewDeleteFileTool(deps DirToolDeps) (einotool.BaseTool, error) {
	return utils.InferTool("delete_file",
		"删除授权目录内的文件或目录（相对路径）。非空目录须 recursive=true（含全部内容，不可恢复——danger 档下每次删除前会请求人工确认）。不能删除授权根本身。",
		func(_ context.Context, in deleteFileIn) (*deleteFileOut, error) {
			rel := strings.TrimSpace(in.Path)
			if rel == "" || strings.Contains(rel, "..") {
				return &deleteFileOut{Path: in.Path, Error: fmt.Sprintf("path 不合法: %q", in.Path)}, nil
			}
			full, err := fsutil.SafeJoin(deps.Root, filepath.FromSlash(rel))
			if err != nil {
				return &deleteFileOut{Path: in.Path, Error: fmt.Sprintf("路径越界: %v", err)}, nil
			}
			if filepath.Clean(full) == filepath.Clean(deps.Root) {
				return &deleteFileOut{Path: in.Path, Error: "不能删除授权根目录本身"}, nil
			}
			// 符号链接逃逸校验：目标经链接解析后落在授权根之外（或目标不存在）即拒绝——
			// 与 SafeJoin 的词法闸构成删除的双闸（删除不可逆，防线取严）
			real, rerr := filepath.EvalSymlinks(full)
			if rerr != nil {
				return &deleteFileOut{Path: in.Path, Error: rerr.Error()}, nil
			}
			if absReal, aerr := filepath.Abs(real); aerr == nil {
				if absRoot, berr := filepath.Abs(deps.Root); berr == nil && absReal != absRoot && !fsutil.Within(absRoot, absReal) {
					return &deleteFileOut{Path: in.Path, Error: "目标经符号链接指向授权根之外，拒绝删除"}, nil
				}
			}
			if _, serr := os.Lstat(full); serr != nil {
				return &deleteFileOut{Path: in.Path, Error: serr.Error()}, nil
			}
			var derr error
			if in.Recursive {
				derr = os.RemoveAll(full)
			} else {
				derr = os.Remove(full)
				if derr != nil {
					// 非空目录（os.Remove 对目录要求为空）：给人数得清的人话指引
					if entries, rerr := os.ReadDir(full); rerr == nil && len(entries) > 0 {
						derr = fmt.Errorf("目录非空（%d 项）——recursive=true 递归删除（不可恢复）", len(entries))
					}
				}
			}
			if derr != nil {
				return &deleteFileOut{Path: in.Path, Error: derr.Error()}, nil
			}
			return &deleteFileOut{Deleted: true, Path: filepath.ToSlash(rel), Recursive: in.Recursive}, nil
		})
}

// safeWritePath 写路径安全解析：词法约束（相对/无 ..）→ 建父目录（仅根内）→ 实路径符号链接
// 逃逸校验（SafeJoin 对「父目录尚不存在」的新建路径会拒绝，写场景先建目录再验实路径）。
func safeWritePath(root, rel string) (string, error) {
	rel = filepath.FromSlash(strings.TrimSpace(rel))
	if rel == "" || filepath.IsAbs(rel) {
		return "", fsutil.ErrPathOutside
	}
	if c := filepath.Clean(rel); c == ".." || strings.HasPrefix(c, ".."+string(os.PathSeparator)) {
		return "", fsutil.ErrPathOutside
	}
	full := filepath.Join(root, rel)
	if !fsutil.Within(root, full) {
		return "", fsutil.ErrPathOutside
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	realDir, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	if !fsutil.Within(realRoot, realDir) {
		return "", fsutil.ErrPathOutside
	}
	return full, nil
}

// isTextual 粗判文本（含 NUL 即按二进制跳过）。
func isTextual(b []byte) bool {
	limit := len(b)
	if limit > 8000 {
		limit = 8000
	}
	for _, c := range b[:limit] {
		if c == 0 {
			return false
		}
	}
	return true
}
