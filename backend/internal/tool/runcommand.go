package tool

// REQ-225②/M53 沙箱执行纵深：run_command 通用命令原语（sh -c）——沙箱执行世界形态。
// REQ-630-041f/M438 智能体执行基础件：run_command 进程内主机形态（agent.host_exec 显式开关）
// ——默认关、绑定目录+审批 danger/all 三前置由装配层把关（chat/assembler.go stepFileTools）；
// 语义取 dsh bash 可取处（123 号 §4.4）：cwd 固定绑定目录、超时默认 120s 上限 600s、退出码作
// 数据回喂（[exit code: N]+一句查因提示）、输出保尾 64000 字节+完整输出落盘
// .ontoagents/jobs/<id>.log、run_in_background 返回 job id+job_output/job_status/job_kill 三工具、
// 超时转后台不丢弃部分产物。**这不是沙箱**：主机形态只靠开关+审批+cmdGuard 兜底，不宣称隔离。
// 后台 job 表为进程内存态——后端重启即失（job_status 对未知 id 如实返回 lost）。
// 沙箱世界口径不变（30s/120s/8K 头截/sh -c 固定）；平台无开关进程恒不装配（构造双保险不变）。

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"
	utils "github.com/cloudwego/eino/components/tool/utils"

	"github.com/ontoagents/ontoagents/backend/internal/fsutil"
)

// RunCommandDeps run_command 装配依赖（WorkDir=绑定目录，空=容器工作目录）。
type RunCommandDeps struct {
	WorkDir   string        // 命令工作目录（=volume 绑定的 agent work_dir；须绝对路径）
	Timeout   time.Duration // 单命令超时（沙箱形态：空=30s 上限 120s；主机形态忽略，用入参 timeout_sec）
	MaxOutput int           // 输出保留 rune 数（沙箱空=8K 头部截断；主机空=64000 保尾）
	HostExec  bool          // REQ-630-041f/M438：进程内主机执行形态（agent.host_exec=true 装配）
}

// hostExecLimits 主机形态语义常量（123 号 §4.4）。
const (
	hostExecDefaultTimeout = 120 * time.Second
	hostExecMaxTimeout     = 600 * time.Second
	hostExecMaxOutput      = 64000 // 保尾 rune 数
	hostJobsDir            = ".ontoagents/jobs"
)

// sandboxExecWorld 当前进程是否处于沙箱执行世界（agentd 容器内装配期置位）。
func sandboxExecWorld() bool { return os.Getenv("SANDBOX_EXEC_WORLD") == "1" }

// SandboxExecWorld 导出判断（装配层闸门用；测试可经 t.Setenv 控制）。
func SandboxExecWorld() bool { return sandboxExecWorld() }

type runCommandIn struct {
	Command string `json:"command" jsonschema:"description=要执行的命令（sh -c / Windows cmd /C 语义，可含管道与重定向）"`
	// REQ-630-041f/M438：主机形态扩展（沙箱形态忽略——固定 30s/120s）
	TimeoutSec      int  `json:"timeout_sec,omitempty" jsonschema:"description=超时秒数（默认 120，上限 600）"`
	RunInBackground bool `json:"run_in_background,omitempty" jsonschema:"description=后台执行：立即返回 job id，用 job_output/job_status/job_kill 跟进"`
}

// ---- 主机后台 job 注册表（进程内存态；重启即失——诚实边界） ----

type hostJob struct {
	ID         string
	Done       chan struct{}
	ExitCode   int
	Killed     bool
	Output     bytes.Buffer
	OutputPath string
	StartedAt  time.Time
	proc       *os.Process // 后台运行中的进程句柄（job_kill 用；锁内读写）
}

var hostJobs = struct {
	mu sync.Mutex
	m  map[string]*hostJob
}{m: map[string]*hostJob{}}

func hostJobPut(j *hostJob) {
	hostJobs.mu.Lock()
	hostJobs.m[j.ID] = j
	hostJobs.mu.Unlock()
}

func hostJobGet(id string) (*hostJob, bool) {
	hostJobs.mu.Lock()
	defer hostJobs.mu.Unlock()
	j, ok := hostJobs.m[id]
	return j, ok
}

// hostShell 主机形态 shell 选择：有 sh 用 sh -c，否则 Windows cmd /C（工具描述如实写明）。
func hostShell() (bin string, arg string, label string) {
	if p, err := exec.LookPath("sh"); err == nil {
		return p, "-c", "sh -c"
	}
	return "cmd", "/C", "cmd /C"
}

// runHostCommandCore 主机命令同步执行：超时→exit 124+killed；其余按退出码。
func runHostCommandCore(ctx context.Context, shellBin, shellArg, command, workDir string, timeout time.Duration) (int, string, bool) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, shellBin, shellArg, command)
	if workDir != "" {
		cmd.Dir = workDir
	}
	setHostProcGroup(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		return -1, err.Error(), false
	}
	err := cmd.Wait()
	exit := 0
	killed := false
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			exit, killed = 124, true
		} else if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else if ctx.Err() == context.Canceled {
			exit, killed = 130, true
		} else {
			return -1, err.Error(), false
		}
	}
	return exit, buf.String(), killed
}

// keepTail 保尾截断（REQ-630：主机形态保尾——末段输出更接近结论；全文留落盘文件）。
func keepTail(text string, max int) string {
	rn := []rune(text)
	if len(rn) <= max {
		return text
	}
	return fmt.Sprintf("…[头部截断，完整输出见落盘文件]\n%s", string(rn[len(rn)-max:]))
}

// hostExitNote 非零退出码数据化提示（先查因不盲试——123 号 §4.4 沿 dsh bash 纪律）。
func hostExitNote(exit int) string {
	if exit == 0 {
		return ""
	}
	return fmt.Sprintf("\n[exit code: %d]\n命令以非零退出码结束——先查失败原因（命令拼写/依赖缺失/路径/权限）再继续，不要盲目重试。", exit)
}

// NewRunCommandTool 构造 run_command 工具（沙箱执行世界 或 主机 host_exec 形态——双保险不变）。
func NewRunCommandTool(d RunCommandDeps) (einotool.BaseTool, error) {
	if !sandboxExecWorld() && !d.HostExec {
		return nil, fmt.Errorf("run_command 仅在沙箱执行世界（SANDBOX_EXEC_WORLD）或主机开关（host_exec）下可用")
	}
	if d.WorkDir != "" && !fsutil.IsAbsDir(d.WorkDir) { // 跨平台绝对判定（REQ-321）
		return nil, fmt.Errorf("run_command 工作目录须为绝对路径: %q", d.WorkDir)
	}
	if !d.HostExec { // ---- 沙箱形态：既有语义零变化 ----
		if d.Timeout <= 0 {
			d.Timeout = 30 * time.Second
		}
		if d.Timeout > 120*time.Second {
			d.Timeout = 120 * time.Second
		}
		if d.MaxOutput <= 0 {
			d.MaxOutput = 8 * 1024
		}
		desc := fmt.Sprintf("在沙箱工作目录内执行一条 shell 命令（sh -c），返回 JSON {exit_code,output}。危险命令会被 cmdGuard 拒绝；超时 %ds；输出超长截断。用于构建、测试、查看环境等本地任务。", int(d.Timeout.Seconds()))
		return utils.InferTool("run_command", desc, func(ctx context.Context, in runCommandIn) (map[string]any, error) {
			if strings.TrimSpace(in.Command) == "" {
				return map[string]any{"error": "缺少 command 参数"}, nil
			}
			if ok, why := CommandGuard(in.Command); !ok {
				return map[string]any{"denied": why + "（cmdGuard）"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, d.Timeout)
			defer cancel()
			cmd := exec.CommandContext(cctx, "sh", "-c", in.Command)
			if d.WorkDir != "" {
				cmd.Dir = d.WorkDir
			}
			out, err := cmd.CombinedOutput()
			exit := 0
			if err != nil {
				if cctx.Err() == context.DeadlineExceeded {
					exit = 124
					out = append(out, []byte("\n[run_command] 超时（"+d.Timeout.String()+"）")...)
				} else if ee, ok := err.(*exec.ExitError); ok {
					exit = ee.ExitCode()
				} else {
					return map[string]any{"error": err.Error()}, nil
				}
			}
			text := strings.TrimSpace(string(out))
			rn := []rune(text)
			if len(rn) > d.MaxOutput {
				text = string(rn[:d.MaxOutput]) + fmt.Sprintf("\n…[输出截断，共 %d 字符]", len(rn))
			}
			return map[string]any{"exit_code": exit, "output": text}, nil
		})
	}
	// ---- 主机形态（REQ-630-041f/M438） ----
	if d.MaxOutput <= 0 {
		d.MaxOutput = hostExecMaxOutput
	}
	shellBin, shellArg, shellLabel := hostShell()
	desc := fmt.Sprintf(
		"在绑定工作目录内执行一条 shell 命令（%s 语义），返回 JSON {exit_code,output[,job_id,output_path]}。"+
			"非零退出码作为数据返回（附 [exit code: N] 标记），先查失败原因再继续，不要盲目重试。"+
			"危险命令会被 cmdGuard 拒绝；默认超时 120s（timeout_sec 可调上限 600s，超时转后台不丢产物）；"+
			"输出超长保尾截断（完整输出落盘 %s/<id>.log）；run_in_background=true 立即返回 job id（job_output/job_status/job_kill 跟进）。"+
			"注意：本工具在宿主机直接执行（非沙箱隔离），仅限绑定目录内的构建/测试/查看类本地任务。", shellLabel, hostJobsDir)
	return utils.InferTool("run_command", desc, func(ctx context.Context, in runCommandIn) (map[string]any, error) {
		if strings.TrimSpace(in.Command) == "" {
			return map[string]any{"error": "缺少 command 参数"}, nil
		}
		if ok, why := CommandGuard(in.Command); !ok {
			return map[string]any{"denied": why + "（cmdGuard）"}, nil
		}
		timeout := hostExecDefaultTimeout
		if in.TimeoutSec > 0 {
			timeout = time.Duration(in.TimeoutSec) * time.Second
			if timeout > hostExecMaxTimeout {
				timeout = hostExecMaxTimeout
			}
		}
		jobID := fmt.Sprintf("hostj-%x", time.Now().UnixNano())
		outPath := ""
		if d.WorkDir != "" {
			outPath = filepath.Join(d.WorkDir, filepath.FromSlash(hostJobsDir), jobID+".log")
			_ = os.MkdirAll(filepath.Dir(outPath), 0o755)
		}
		if in.RunInBackground {
			return startHostJob(shellBin, shellArg, in.Command, d.WorkDir, outPath, jobID), nil
		}
		exit, out, killed := runHostCommandCore(ctx, shellBin, shellArg, in.Command, d.WorkDir, timeout)
		if exit == -1 {
			return map[string]any{"error": out}, nil
		}
		if outPath != "" {
			_ = os.WriteFile(outPath, []byte(out), 0o644)
		}
		if killed { // 超时转后台（dsh promoteOnTimeout 口径）：部分产物不丢
			j := &hostJob{ID: jobID, Done: make(chan struct{}), ExitCode: exit, OutputPath: outPath, StartedAt: time.Now()}
			j.Output.WriteString(out)
			close(j.Done)
			hostJobPut(j)
			text := keepTail(out, d.MaxOutput) + fmt.Sprintf("\n[run_command] 超时（%s）——已转后台 job %s（job_output 可续取）", timeout, jobID)
			return map[string]any{"exit_code": exit, "output": text, "job_id": jobID, "output_path": outPath}, nil
		}
		text := strings.TrimRight(keepTail(out, d.MaxOutput)+hostExitNote(exit), "\n")
		res := map[string]any{"exit_code": exit, "output": text}
		if outPath != "" {
			res["output_path"] = outPath
		}
		return res, nil
	})
}

// startHostJob 后台启动：立即返回 job id；完成态经 Done；完整输出落盘。
func startHostJob(shellBin, shellArg, command, workDir, outPath, jobID string) map[string]any {
	j := &hostJob{ID: jobID, Done: make(chan struct{}), OutputPath: outPath, StartedAt: time.Now()}
	hostJobPut(j)
	cmd := exec.Command(shellBin, shellArg, command)
	if workDir != "" {
		cmd.Dir = workDir
	}
	setHostProcGroup(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		close(j.Done)
		j.ExitCode = -1
		j.Output.WriteString(err.Error())
		return map[string]any{"job_id": jobID, "status": "failed", "error": err.Error()}
	}
	hostJobs.mu.Lock()
	j.proc = cmd.Process
	hostJobs.mu.Unlock()
	go func() {
		defer func() {
			hostJobs.mu.Lock()
			j.Output = buf
			hostJobs.mu.Unlock()
			if outPath != "" {
				_ = os.WriteFile(outPath, buf.Bytes(), 0o644)
			}
			close(j.Done)
		}()
		err := cmd.Wait() // Start 已调——此处等待收尾（Run 会重复 Start 报 already started）
		if j.Killed {
			j.ExitCode = 137
			return
		}
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				j.ExitCode = ee.ExitCode()
			} else {
				j.ExitCode = -1
				buf.WriteString("\n[job error] " + err.Error()) // 启动/等待层错误可见（不静默吞）
			}
		}
	}()
	return map[string]any{
		"job_id": jobID, "status": "running", "output_path": outPath,
		"note": "后台执行中——job_output（可阻塞等待）取结果，job_status 查状态，job_kill 终止。",
	}
}

// ---- 后台 job 三工具（主机形态装配） ----

type jobOutputIn struct {
	JobID   string `json:"job_id" jsonschema:"required"`
	WaitSec int    `json:"wait_sec,omitempty" jsonschema:"description=阻塞等待秒数（0=立即返回当前输出；上限 60）"`
}

// NewJobOutputTool job_output：取后台 job 输出（可选阻塞等待完成；保尾 64000）。
func NewJobOutputTool() (einotool.BaseTool, error) {
	return utils.InferTool("job_output",
		"读取后台命令 job 的输出（wait_sec 0~60 阻塞等待；完成返回 exit_code 与保尾输出，未完成返回 running+输出尾部）。",
		func(_ context.Context, in jobOutputIn) (map[string]any, error) {
			j, ok := hostJobGet(strings.TrimSpace(in.JobID))
			if !ok {
				return map[string]any{"error": "job 不存在（进程内存态，后端重启后即失）", "status": "lost"}, nil
			}
			if in.WaitSec > 0 {
				if in.WaitSec > 60 {
					in.WaitSec = 60
				}
				select {
				case <-j.Done:
				case <-time.After(time.Duration(in.WaitSec) * time.Second):
				}
			}
			hostJobs.mu.Lock()
			out := j.Output.String()
			hostJobs.mu.Unlock()
			select {
			case <-j.Done:
				st := "done"
				if j.Killed {
					st = "killed"
				}
				text := strings.TrimRight(keepTail(out, hostExecMaxOutput)+hostExitNote(j.ExitCode), "\n")
				return map[string]any{"job_id": j.ID, "status": st, "exit_code": j.ExitCode, "output": text, "output_path": j.OutputPath}, nil
			default:
				return map[string]any{"job_id": j.ID, "status": "running", "output_tail": keepTail(out, 4000), "output_path": j.OutputPath}, nil
			}
		})
}

type jobStatusIn struct {
	JobID string `json:"job_id" jsonschema:"required"`
}

// NewJobStatusTool job_status：查后台 job 状态（running/done/killed/lost——lost=进程内存态失效）。
func NewJobStatusTool() (einotool.BaseTool, error) {
	return utils.InferTool("job_status",
		"查询后台命令 job 的状态（running/done/killed/lost——lost=进程内存态已失效，如后端重启，需重跑命令）。",
		func(_ context.Context, in jobStatusIn) (map[string]any, error) {
			j, ok := hostJobGet(strings.TrimSpace(in.JobID))
			if !ok {
				return map[string]any{"job_id": in.JobID, "status": "lost", "note": "job 表为进程内存态，后端重启后失效；请重跑命令"}, nil
			}
			select {
			case <-j.Done:
				st := "done"
				if j.Killed {
					st = "killed"
				}
				return map[string]any{"job_id": j.ID, "status": st, "exit_code": j.ExitCode, "output_path": j.OutputPath}, nil
			default:
				return map[string]any{"job_id": j.ID, "status": "running", "started_at": j.StartedAt.Format(time.RFC3339), "output_path": j.OutputPath}, nil
			}
		})
}

type jobKillIn struct {
	JobID string `json:"job_id" jsonschema:"required"`
}

// NewJobKillTool job_kill：终止后台 job（Windows taskkill /T 整树；unix 进程组信号——
// 沿 companion/procgroup 同构在 tool 包内复刻【companion 依赖 chat，tool 不能反向引入】）。
func NewJobKillTool() (einotool.BaseTool, error) {
	return utils.InferTool("job_kill",
		"终止仍在运行的后台命令 job（整树终止；已结束的 job 返回其退出码，无需终止）。",
		func(_ context.Context, in jobKillIn) (map[string]any, error) {
			j, ok := hostJobGet(strings.TrimSpace(in.JobID))
			if !ok {
				return map[string]any{"job_id": in.JobID, "status": "lost"}, nil
			}
			select {
			case <-j.Done:
				return map[string]any{"job_id": j.ID, "status": "done", "exit_code": j.ExitCode, "note": "job 已结束，无需终止"}, nil
			default:
			}
			j.Killed = true
			hostJobs.mu.Lock()
			proc := j.proc
			hostJobs.mu.Unlock()
			if proc != nil {
				if err := killHostProcTree(proc.Pid); err != nil {
					return map[string]any{"job_id": j.ID, "status": "running", "error": err.Error()}, nil
				}
			}
			return map[string]any{"job_id": j.ID, "status": "killing", "note": "终止信号已发出——job_status 确认收尾"}, nil
		})
}

// ---- 主机进程组助手（tool 包内复刻——companion 依赖 chat 不能反向引入；同构 companion/procgroup） ----
