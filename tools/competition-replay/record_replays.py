#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""三个典型需求场景的回放录制器（比赛交付物「可访问系统说明」的回放文件由此产出）。

真实后端二进制（隔离实例、全新空库）＋确定性桩模型：把「软件研发交付」场景的三个典型需求从建父任务
跑到整体确认，途中以人工身份做确认 / 审批 / 插话 / 打回路线图 / 分歧裁决 / 暂停恢复 / 打回重做 /
受阻节点处置，最后经 GET /api/tasks/{id}/process/export 导出回放文件（ontoagents-replay v1，
可在过程视图「导入回放」里打开）。

诚实口径：回放里的模型输出由桩模型按 replay_scripts.py 的脚本给出（文件写入、go test、A2A 往返、
状态机流转都是真实后端跑出来的），不代表真实大模型的效果；换真实模型重录见可访问系统说明。

用法（仓库根目录下执行；依赖 Go 1.25+ 与 Python 3，全部标准库）：
    python tools/competition-replay/record_replays.py --out <输出目录> [--work <工作目录>] [--build] [--only replay2]
    python tools/competition-replay/record_replays.py --discover    # 只跑到设计阶段并打印装配到的工具清单
    python tools/competition-replay/record_replays.py --seed-starters <目录>   # 不启动后端：只导出三个场景的起始代码
    环境变量 OA_HOLD_DIR 指向的目录里预置了 <驻点名>.want 时，录制在对应人工介入点停住等待截图
    （放行 = 在该目录放 <驻点名>.go；不设或没有 .want 文件时录制行为不变）。
"""

import argparse
import http.client
import importlib
import json
import os
import re
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.stdout.reconfigure(encoding="utf-8")
sys.stderr.reconfigure(encoding="utf-8")

INLINE = ("【插话】", "【纠偏】")
SETTLED = ("waiting", "done", "cancelled")


def content_text(c):
    if isinstance(c, list):
        return " ".join(p.get("text", "") for p in c if isinstance(p, dict))
    return c if isinstance(c, str) else ""


class RunError(Exception):
    pass


class WaitAbort(RunError):
    """等待过程中发现状态走偏——不被轮询吞掉，直接让录制失败并给出原因。"""


# ---------------------------------------------------------------------------
# 桩模型：按「场景＋子任务标题＋已完成的工具调用」决定下一步（无状态，重入不重放）
# ---------------------------------------------------------------------------

class Ctx:
    """一次模型请求的解读结果。"""

    def __init__(self, system, tools, msgs, engine):
        self.system = system
        self.tools = tools
        self.engine = engine
        start = 0
        for i in range(len(msgs) - 1, -1, -1):
            m = msgs[i]
            if m.get("role") == "user" and not content_text(m.get("content")).startswith(INLINE):
                start = i
                break
        self.user0 = content_text(msgs[start].get("content")) if msgs and msgs[start].get("role") == "user" else ""
        self.inline = [content_text(m.get("content")) for m in msgs[start:]
                       if m.get("role") == "user" and content_text(m.get("content")).startswith(INLINE)]
        self.msgs = msgs
        self.results = []
        self.reads = {}
        self.by_key = {}  # 步骤 key -> 最近一次工具返回原文
        self.done_all = set()
        self.done_run = set()
        pending = []  # [key, path, 是否本轮运行内] 按调用顺序等待结果的工具调用
        for i, m in enumerate(msgs):
            role = m.get("role")
            if role == "assistant":
                for tc in m.get("tool_calls") or []:
                    fn = tc.get("function") or {}
                    try:
                        args = json.loads(fn.get("arguments") or "{}")
                    except ValueError:
                        args = {}
                    pending.append([engine.call_key(fn.get("name") or "", args),
                                    args.get("path") if isinstance(args, dict) else None, i >= start])
            elif role == "tool":
                text = content_text(m.get("content"))
                self.results.append(text)
                key, path, in_run = pending.pop(0) if pending else ("", None, False)
                # 被暂停/停止打断的调用，平台补的是「结果未知」合成文本——不算做过，按需要重做（写文件幂等）
                if not key or "结果未知" in text:
                    continue
                self.done_all.add(key)
                if in_run:
                    self.done_run.add(key)
                self.by_key[key] = text
                if key.startswith("read_file:") and path:
                    self.reads[path] = _output(text)

    def has_inline(self, marker):
        return any(t.startswith(marker) for t in self.inline)


def _result_json(text):
    if not isinstance(text, str):
        return None
    try:
        return json.loads(text)
    except ValueError:
        pass
    start = text.find("{")
    while start >= 0:
        depth = 0
        for i in range(start, len(text)):
            if text[i] == "{":
                depth += 1
            elif text[i] == "}":
                depth -= 1
                if depth == 0:
                    try:
                        return json.loads(text[start:i + 1])
                    except ValueError:
                        break
        start = text.find("{", start + 1)
    return None


def _output(text):
    obj = _result_json(text)
    if isinstance(obj, dict):
        for k in ("output", "content", "text", "result"):
            if isinstance(obj.get(k), str):
                return obj[k]
    return text if isinstance(text, str) else ""


def _role_id(system, name):
    m = re.search(re.escape(name) + r"》（id=([^）)]+)）|" + re.escape(name) + r"（id=([^）)]+)）", system)
    return (m.group(1) or m.group(2)) if m else None


def _skill_id(system):
    m = re.search(r"skill_id=([0-9A-Za-z_-]+)", system)
    return m.group(1) if m else ""


def _done_task_id(text):
    """从 subtask_list 返回里找一个已完成子任务的任务 id（取不到返回空串）。"""
    def walk(v):
        if isinstance(v, dict):
            tid = v.get("task_id") or v.get("id")
            if isinstance(tid, str) and tid and (
                    v.get("state") == "done" or v.get("status") == "done"):
                return tid
            for x in v.values():
                r = walk(x)
                if r:
                    return r
        elif isinstance(v, list):
            for x in v:
                r = walk(x)
                if r:
                    return r
        return ""
    found = walk(_result_json(text))
    return found or ""


class Stub:
    def __init__(self, port, logdir):
        self.port = port
        self.logdir = logdir
        self.lock = threading.Lock()
        self.seq = 0
        self.gates = {}
        self.fired = set()
        self.current = None       # 当前场景（驱动面在开录前设置）
        self.a2a_prefix = ""      # A2A 连接器名（成员工具以它开头）
        self.seen_tools = {}      # 步骤 key -> 该请求装配到的工具清单
        self.server = None

    # ---- gate：到指定步骤先停住，等驱动面做完人工介入再放行 ----
    def gate(self, name):
        with self.lock:
            g = self.gates.get(name)
            if g is None:
                g = {"arrived": threading.Event(), "release": threading.Event()}
                self.gates[name] = g
            return g

    def wait_gate(self, name, timeout=120):
        g = self.gate(name)
        if not g["arrived"].wait(timeout):
            raise RunError("桩模型没有走到 gate %s" % name)

    def release(self, name):
        self.gate(name)["release"].set()

    # ---- 调用身份：步骤 key ----
    def call_key(self, name, args):
        if name in ("read_file", "write_file", "edit_file"):
            return "%s:%s" % (name, args.get("path"))
        if name == "run_command":
            return "run_command:%s" % args.get("command")
        if name == "submit_review":
            return "submit_review:%s" % args.get("position")
        if name == "load_skill":
            return "load_skill:%s" % args.get("name")
        if name.endswith("__test_report_parse"):
            return "test_report_parse:go test -json"
        if self.a2a_prefix and name.startswith(self.a2a_prefix):
            return "a2a:delegate"
        return "%s:%s" % (name, json.dumps(args, ensure_ascii=False, sort_keys=True)[:160])

    def pick(self, tools, suffix):
        return next((t for t in tools if t.endswith(suffix)), "")

    # ---- 决策入口 ----
    def decide(self, req):
        msgs = req.get("messages") or []
        system = "\n".join(content_text(m.get("content")) for m in msgs if m.get("role") == "system")
        tools = [((t.get("function") or {}).get("name") or "") for t in (req.get("tools") or [])]
        ctx = Ctx(system, tools, msgs, self)
        sc = self.current
        if any(m.get("role") == "user" and content_text(m.get("content")).startswith("你是个人工作记忆整理助手")
               for m in msgs):
            return ctx, ("raw", '{"memories":[]}')
        if "你是外部团队的报表导出专家" in system:
            return ctx, ("text", sc["external"]["answer"])
        # 阶段唤醒轮（留空的阶段轮到时填实）——其余带编排协议的轮次都是出计划 / 按打回意见重出计划
        if "下一个阶段还没有子任务" in ctx.user0:
            return ctx, self.orchestrator_wake(ctx, sc)
        if "编排协议（分层任务）" in system or "编排进度（分层任务）" in system:
            return ctx, self.orchestrator_plan(ctx, sc)
        script, title = self.find_script(ctx, sc)
        if script is None:
            return ctx, ("text", "（桩模型未识别本次请求，按无动作收束）")
        return ctx, self.child(ctx, sc, script, title)

    def orchestrator_plan(self, ctx, sc):
        done = ctx.done_run
        if any(k.startswith("plan_propose") for k in done):
            stages = sc["plan_v2"] if "路线图被用户打回" in ctx.user0 else sc["plan"]
            total = sum(len(s["subtasks"]) for s in stages)
            later = "、".join("「%s」" % s["name"] for s in stages if not s["subtasks"])
            return ("text", "已提交路线图（%d 个阶段、%d 个预填子任务%s）。请在预览卡核对依赖与负责人后确认。"
                    % (len(stages), total, "，%s阶段留空、轮到时再填实" % later if later else ""))
        if "路线图被用户打回" in ctx.user0:
            return ("tool", "plan_propose", {"complexity": "high", "split": True, "skill_id": _skill_id(ctx.system),
                                             "stages": self.build_plan(sc["plan_v2"], ctx.system)})
        if any(k.startswith("load_skill") for k in done):
            return ("tool", "plan_propose", {"complexity": "high", "split": True, "skill_id": _skill_id(ctx.system),
                                             "stages": self.build_plan(sc["plan"], ctx.system)})
        return ("tool", "load_skill", {"name": "软件交付"})

    def orchestrator_wake(self, ctx, sc):
        done = ctx.done_run
        if any(k.startswith("subtask_create") for k in done):
            return ("text", "已落实下一阶段的子任务并声明依赖与负责人，本轮收束。")
        if any(k.startswith("deliverable_read") for k in done):
            return self.wake_create(ctx, sc)
        if any(k.startswith("subtask_list") for k in done):
            tid = _done_task_id(ctx.results[-1] if ctx.results else "")
            if tid:
                return ("tool", "deliverable_read", {"subtask_id": tid})
            return self.wake_create(ctx, sc)
        return ("tool", "subtask_list", {})

    def wake_create(self, ctx, sc):
        stage_no, subs = sorted(sc["wake"].items())[0]
        stage = next(s for s in sc["plan"] if s["name"] and not s["subtasks"])
        return ("tool", "subtask_create", {"stage_no": int(stage_no),
                                           "subtasks": self.build_plan(
                                               [{"name": stage["name"], "gate": stage["gate"], "subtasks": subs}],
                                               ctx.system)[0]["subtasks"]})

    @staticmethod
    def _calls(ctx):
        return [(tc.get("function") or {}).get("name") or ""
                for m in ctx.msgs if m.get("role") == "assistant" for tc in (m.get("tool_calls") or [])]

    def build_plan(self, stages, system):
        out = []
        for st in stages:
            subs = []
            for s in st["subtasks"]:
                n = {"id": s["id"], "title": s["title"], "goal": s["goal"],
                     "acceptance": list(s["acceptance"]), "depends_on": list(s.get("depends_on") or [])}
                if s["assignee"].startswith("team:"):
                    pid = _role_id(system, s["assignee"][5:])
                    if not pid:
                        raise RunError("编排简报的可指派清单里没有团队「%s」" % s["assignee"][5:])
                    n["assignee_type"] = "project"
                    n["assignee_id"] = pid
                else:
                    rid = _role_id(system, s["assignee"])
                    if not rid:
                        raise RunError("编排简报的可指派清单里没有角色「%s」" % s["assignee"])
                    n["assignee_id"] = rid
                subs.append(n)
            out.append({"name": st["name"], "gate": st["gate"], "subtasks": subs})
        return out

    def find_script(self, ctx, sc):
        titles = sc["scripts"].keys()
        m = re.search(r"标题：(.+)", ctx.system)
        title = m.group(1).strip() if m else ""
        if title in titles:
            return sc["scripts"][title], title
        # 团队会话等形态标题不在「# 当前任务」行：退一步按出现过的脚本标题匹配
        for t in titles:
            if t in ctx.system or t in ctx.user0:
                return sc["scripts"][t], t
        return None, title

    def child(self, ctx, sc, script, title):
        rework = ctx.user0.startswith("【打回】")
        if rework:
            steps, final, done = script.get("rework_steps", []), script.get("rework_final") or script["final"], ctx.done_run
        else:
            steps, final, done = list(script["steps"]), script["final"], ctx.done_all
            for marker, extra in (script.get("extras") or {}).items():
                if ctx.has_inline(marker):
                    steps = steps + extra
        for st in steps:
            if st["key"] in done:
                continue
            return self.step(ctx, sc, script, title, st)
        gate = script.get("final_gate")
        if gate and gate not in self.fired:
            self.fired.add(gate)
            g = self.gate(gate)
            g["arrived"].set()
            g["release"].wait(180)
        return ("text", final(ctx))

    def step(self, ctx, sc, script, title, st):
        gate = st.get("gate")
        if gate and gate not in self.fired:
            self.fired.add(gate)
            g = self.gate(gate)
            g["arrived"].set()
            g["release"].wait(180)
        if st.get("delay"):
            time.sleep(st["delay"])
        name = st["tool"]
        args = st["args"](ctx) if callable(st["args"]) else json.loads(json.dumps(st["args"], ensure_ascii=False))
        if name == "testreport":
            name = self.pick(ctx.tools, "__test_report_parse")
        elif name == "@a2a":
            name = next((t for t in ctx.tools if self.a2a_prefix and self.a2a_prefix in t), "")
            args = {"request": sc["external"]["request"]}
        self.seen_tools[title + " / " + st["key"]] = list(ctx.tools)
        if not name:
            return ("text", "STUB ERROR: 工具未装配（步骤 %s，现有工具：%s）" % (st["key"], ", ".join(ctx.tools)))
        return ("tool", name, args)


STUB = None  # 进程内单例（Handler 经它访问）


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def send_json(self, code, obj):
        data = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _stream(self, chunks):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        base = {"id": "stub", "model": "stub", "created": 0, "object": "chat.completion.chunk"}
        for ch in chunks:
            self.wfile.write(("data: " + json.dumps({**base, "choices": [ch]}, ensure_ascii=False) + "\n\n").encode("utf-8"))
            self.wfile.flush()
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()
        self.close_connection = True

    def reply_text(self, req, text):
        if req.get("stream"):
            parts = [p for p in re.split(r"(\n\n+)", text) if p]
            chunks = [{"index": 0, "delta": {"role": "assistant", "content": p}, "finish_reason": None} for p in parts]
            chunks.append({"index": 0, "delta": {}, "finish_reason": "stop"})
            self._stream(chunks)
        else:
            self.send_json(200, {"id": "stub", "object": "chat.completion", "model": "stub", "created": 0,
                                 "choices": [{"index": 0, "message": {"role": "assistant", "content": text},
                                              "finish_reason": "stop"}],
                                 "usage": {"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}})

    def reply_tool(self, req, name, args):
        call = {"id": "call_" + re.sub(r"[^0-9A-Za-z_-]", "_", name)[-24:], "type": "function",
                "function": {"name": name, "arguments": json.dumps(args, ensure_ascii=False)}}
        if req.get("stream"):
            self._stream([{"index": 0, "delta": {"role": "assistant", "tool_calls": [{"index": 0, **call}]},
                           "finish_reason": None},
                          {"index": 0, "delta": {}, "finish_reason": "tool_calls"}])
        else:
            self.send_json(200, {"id": "stub", "object": "chat.completion", "model": "stub", "created": 0,
                                 "choices": [{"index": 0, "message": {"role": "assistant", "content": None,
                                                                      "tool_calls": [call]},
                                              "finish_reason": "tool_calls"}]})

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        try:
            req = json.loads(raw or b"{}")
        except ValueError:
            req = {}
        path = self.path.split("?")[0]
        if path.endswith("/embeddings") or path.endswith("/embedding"):
            self.send_json(200, {"object": "list", "model": "stub",
                                 "data": [{"object": "embedding", "index": 0, "embedding": [0.0] * 8}],
                                 "usage": {"prompt_tokens": 0, "total_tokens": 0}})
            return
        try:
            ctx, action = STUB.decide(req)
        except Exception as e:  # 决策异常：如实回给后端，驱动面会在状态等待上超时并打印日志
            action, ctx = ("text", "STUB ERROR: %r" % (e,)), None
        with STUB.lock:
            STUB.seq += 1
            seq = STUB.seq
        if STUB.logdir:
            with open(os.path.join(STUB.logdir, "requests.log"), "a", encoding="utf-8") as f:
                head = (ctx.user0 if ctx else "")[:80].replace("\n", " ")
                f.write(json.dumps({"seq": seq, "stream": bool(req.get("stream")), "action": action[0],
                                    "tool": action[1] if action[0] == "tool" else "",
                                    "user": head}, ensure_ascii=False) + "\n")
            with open(os.path.join(STUB.logdir, "system_%04d.txt" % seq), "w", encoding="utf-8") as f:
                f.write(ctx.system if ctx else "")
        try:
            if action[0] == "tool":
                self.reply_tool(req, action[1], action[2])
            else:
                self.reply_text(req, action[1])
        except (BrokenPipeError, ConnectionResetError, ConnectionAbortedError):
            pass


def start_stub(port, logdir):
    global STUB
    STUB = Stub(port, logdir)
    os.makedirs(logdir, exist_ok=True)
    srv = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    srv.daemon_threads = True

    def quiet(*_a, **_k):  # 实例退出时在途请求断连属预期
        pass
    srv.handle_error = quiet
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    STUB.server = srv
    return STUB


# ---------------------------------------------------------------------------
# REST 客户端与后端实例
# ---------------------------------------------------------------------------

class Stream:
    """后台读一条 SSE 响应（运行期间主线程还要做审批等人工动作，不能被流阻塞）。"""

    def __init__(self, api, path, body=None, timeout=900):
        self.events = []
        self.done = threading.Event()
        self.status = None
        self.error = None

        def run():
            try:
                data = json.dumps(body, ensure_ascii=False).encode("utf-8")
                rq = urllib.request.Request(api.base + path, data=data, method="POST",
                                            headers={"Content-Type": "application/json", "Accept": "text/event-stream"})
                with urllib.request.urlopen(rq, timeout=timeout) as resp:
                    self.status = resp.status
                    event = None
                    for line in resp:
                        line = line.decode("utf-8", "replace").rstrip("\r\n")
                        if line.startswith("event:"):
                            event = line[6:].strip()
                        elif line.startswith("data:"):
                            payload = line[5:].strip()
                            try:
                                obj = json.loads(payload)
                            except ValueError:
                                obj = payload
                            self.events.append((event, obj))
                            event = None
            except urllib.error.HTTPError as e:
                self.error = "HTTP %s %s" % (e.code, e.read()[:400].decode("utf-8", "replace"))
            except Exception as e:  # noqa: BLE001 - 如实记录，由调用方判断
                self.error = repr(e)
            finally:
                self.done.set()

        threading.Thread(target=run, daemon=True).start()


class Api:
    """本机回环 REST 客户端。分阶段建连/发送/等响应头/读响应体——哪一段断的如实记下。"""

    SAFE_POST = ("/confirm", "/cancel", "/resolve", "/resume")  # 重复调用幂等的 POST

    def __init__(self, base):
        self.base = base
        u = urllib.parse.urlparse(base)
        self.host, self.port = u.hostname, u.port or 80
        self.trace = []  # (method, path, 断在哪个阶段, 异常)

    def call(self, method, path, body=None, timeout=60):
        data = json.dumps(body, ensure_ascii=False).encode("utf-8") if body is not None else None
        headers = {"Content-Type": "application/json", "Connection": "close"} if data is not None else {
            "Connection": "close"}
        retryable = method in ("GET", "PUT", "DELETE") or path.rstrip("/").endswith(self.SAFE_POST)
        for attempt in range(4):
            conn = http.client.HTTPConnection(self.host, self.port, timeout=timeout)
            stage = "connect"
            try:
                conn.connect()
                stage = "send"
                conn.request(method, path, body=data, headers=headers)
                stage = "headers"
                resp = conn.getresponse()
                stage = "body"
                raw = resp.read()
                return resp.status, raw
            except Exception as e:  # noqa: BLE001
                self.trace.append((method, path, stage, repr(e)))
                if not retryable:
                    return 0, ("响应被重置（断在 %s 阶段：%s）——请求已发出，可能已被处理，未自动重试" % (
                        stage, repr(e))).encode("utf-8")
                if attempt == 3:
                    return 0, repr(e).encode("utf-8")
                time.sleep(0.5 * (attempt + 1))
            finally:
                conn.close()

    def json(self, method, path, body=None, timeout=60):
        code, raw = self.call(method, path, body, timeout)
        text = raw.decode("utf-8", "replace")
        try:
            return code, (json.loads(text) if text.strip() else None), text
        except ValueError:
            return code, None, text


def hold(name, hint=""):
    """截图驻点：仅当环境变量 OA_HOLD_DIR 指向的目录里预置了 <name>.want 时生效——
    等目录里出现 <name>.go 再继续（期间界面停在当前状态，便于截图取证）。
    不设 OA_HOLD_DIR 或没有 .want 文件时直接返回，录制行为不变。"""
    d = os.environ.get("OA_HOLD_DIR")
    if not d:
        return
    want, go = os.path.join(d, name + ".want"), os.path.join(d, name + ".go")
    if not os.path.exists(want):
        return
    for p in (want, go):
        if os.path.exists(p):
            os.remove(p)
    print("[hold] %s 已就绪%s——放置 %s 放行" % (name, ("（%s）" % hint) if hint else "", go), flush=True)
    deadline = time.time() + 1800
    while time.time() < deadline:
        if os.path.exists(go):
            os.remove(go)
            print("[hold] %s 放行" % name, flush=True)
            return
        time.sleep(0.5)
    raise RunError("截图驻点 %s 等待放行超时" % name)


class Instance:
    """一台隔离的平台实例（独立端口、全新空库、独立工作根）。"""

    def __init__(self, name, exe, root, port, plugin_port, web_dist):
        self.name, self.exe, self.root = name, exe, root
        self.port, self.plugin_port, self.web_dist = port, plugin_port, web_dist
        self.base = "http://127.0.0.1:%d" % port
        self.api = Api(self.base)
        self.proc = None
        self.log = None

    def start(self):
        data = os.path.join(self.root, "data")
        for d in (data, os.path.join(data, "projects"), os.path.join(self.root, "empty-kb"),
                  os.path.join(self.root, "empty-docs")):
            os.makedirs(d, exist_ok=True)
        env = os.environ.copy()
        env.update({
            "ADDR": "127.0.0.1:%d" % self.port,
            "DB_PATH": os.path.join(data, "platform.db"),
            "SECRET_KEY_FILE": os.path.join(data, ".secret"),
            "FILES_ROOT": os.path.join(data, "projects"),
            "CONNECTOR_PLUGIN_ADDR": "127.0.0.1:%d" % self.plugin_port,
            "WEB_DIST": self.web_dist,
            "A2A_AGENT_BASE_URL": self.base,
            "KB_VECTOR_BACKEND": "sqlite",
            "KNOWLEDGE_ROOT": os.path.join(self.root, "empty-kb"),
            "DOCS_ROOT": os.path.join(self.root, "empty-docs"),
            "GOWORK": "off",
        })
        self.log = open(os.path.join(self.root, "backend.log"), "ab")
        self.proc = subprocess.Popen([self.exe], env=env, cwd=self.root, stdout=self.log, stderr=subprocess.STDOUT)
        for _ in range(60):
            code, _ = self.api.call("GET", "/healthz", timeout=3)
            if code == 200:
                return
            if self.proc.poll() is not None:
                break
            time.sleep(0.5)
        raise RunError("实例 %s 没有就绪（见 %s）" % (self.name, os.path.join(self.root, "backend.log")))

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(15)
            except subprocess.TimeoutExpired:
                self.proc.kill()
        if self.log:
            self.log.close()


# ---------------------------------------------------------------------------
# 驱动面： seeding ＋ 每个场景的人工动作编排
# ---------------------------------------------------------------------------

class Run:
    def __init__(self, rec, inst, sc):
        self.rec = rec
        self.inst = inst
        self.api = inst.api
        self.sc = sc
        self.agents = {}
        self.notes = []
        self.streams = []

    # ---- 基础 ----
    def get(self, path):
        code, obj, text = self.api.json("GET", path)
        if code != 200:
            raise RunError("GET %s -> %s %s" % (path, code, text[:300]))
        return obj

    def post(self, path, body=None, want=(200, 201)):
        code, obj, text = self.api.json("POST", path, {} if body is None else body)
        if code not in want:
            raise RunError("POST %s -> %s %s" % (path, code, text[:400]))
        return obj

    def stream(self, path, body=None):
        st = Stream(self.api, path, body)
        self.streams.append(st)
        time.sleep(0.3)
        if st.error and st.status is None:
            raise RunError("POST %s 没能建立事件流：%s" % (path, st.error))
        return st

    def note(self, text):
        line = "[人工] " + text if not text.startswith("[") else text
        self.notes.append(text)
        self.rec.log(line)

    def task(self, tid):
        return self.get("/api/tasks/%s" % tid)

    def conv(self, cid):
        return self.get("/api/conversations/%s" % cid)

    def interrupt(self, cid):
        if not cid:
            return None
        raw = self.conv(cid).get("interrupt_state") or ""
        if not raw:
            return None
        try:
            return json.loads(raw) or None
        except ValueError:
            return None

    def child(self, parent, title):
        d = self.get("/api/tasks/%s/children" % parent)
        for g in d.get("groups") or []:
            for t in g.get("tasks") or []:
                if t.get("title") == title:
                    return t
        return None

    def node(self, parent, node_id):
        d = self.get("/api/tasks/%s/children" % parent)
        for n in d.get("nodes") or []:
            if n.get("id") == node_id:
                return n
        return None

    def wait(self, desc, fn, timeout=300):
        deadline = time.time() + timeout
        while time.time() < deadline:
            try:
                v = fn()
            except WaitAbort:
                raise
            except RunError:
                v = None
            if v:
                return v
            time.sleep(0.5)
        raise RunError("等待超时：%s" % desc)

    # ---- 场景准备 ----
    def seed(self):
        sc = self.sc
        stub_port = self.rec.stub_port
        code, obj, text = self.api.json("POST", "/api/model-connections", {
            "name": "stub-model", "conn_type": "chat", "protocol": "openai_compat",
            "base_url": "http://127.0.0.1:%d" % stub_port, "model_name": "stub", "api_key": "stub-key",
            "enabled": True, "is_default": True})
        if code != 201:
            raise RunError("建模型连接失败：%s %s" % (code, text[:300]))
        with open(os.path.join(self.rec.repo, "seeds", "scenarios", "software-delivery", "pack.json"),
                  encoding="utf-8") as f:
            pack = json.load(f)
        receipt = (self.post("/api/settings/import", pack) or {}).get("imported") or {}
        if (receipt.get("agents") or {}).get("created", 0) != 5:
            raise RunError("角色预设包导入回执不符：%s" % json.dumps(receipt, ensure_ascii=False)[:300])
        for a in self.get("/api/agents"):
            self.agents[a["name"]] = a
        skills = [s for s in self.get("/api/skills") if s["name"] == "软件交付"]
        if not skills:
            raise RunError("工作流技能「软件交付」没有落库")
        self.skill = skills[0]

        conn = self.post("/api/connectors", {
            "kind": "devops", "name": "test-report", "description": "测试报告解析（go test -json / junit XML）",
            "config": {"datasource": "testreport"}})
        self.connector = conn
        for role in self.rec.scripts.ROLES:
            a = self.agents.get(role)
            if not a:
                raise RunError("角色预设包里没有「%s」" % role)
            patch = (sc.get("agent_setup") or {}).get(role, {})
            body = dict(a)
            body.update(patch)
            body["approval_exempt"] = list(dict.fromkeys((a.get("approval_exempt") or []) + self.rec.scripts.FILE_TOOLS_EXEMPT))
            if role == "软件测试" and conn["id"] not in (body.get("connectors") or []):
                body["connectors"] = list(body.get("connectors") or []) + [conn["id"]]
            code, _, text = self.api.json("PUT", "/api/agents/%s" % a["id"], body)
            if code != 200:
                raise RunError("更新角色 %s 失败：%s %s" % (role, code, text[:300]))
            self.agents[role] = body

        self.repo_dir = os.path.join(self.rec.work, sc["id"], "repo")
        shutil.rmtree(os.path.join(self.rec.work, sc["id"]), ignore_errors=True)
        os.makedirs(self.repo_dir)
        for rel, content in sc["seed"].items():
            with open(os.path.join(self.repo_dir, *rel.split("/")), "w", encoding="utf-8", newline="\n") as f:
                f.write(content)
        lead = self.agents["交付负责人"]
        eng = self.post("/api/engineerings", {"name": "场景-" + sc["title"], "default_agent_id": lead["id"]})
        self.engineering = eng

    def new_parent(self):
        sc = self.sc
        t = self.post("/api/tasks", {"engineering_id": self.engineering["id"], "title": sc["title"],
                                     "description": sc["description"], "acceptance": sc["acceptance"],
                                     "skill_id": self.skill["id"], "work_dir": self.repo_dir}, want=(201,))
        self.parent = t["id"]
        self.stream("/api/tasks/%s/start" % t["id"], {})
        return t["id"]

    # ---- 人工动作 ----
    def hint(self, cid=""):
        """驻点提示：界面上该打开哪里。"""
        return "工程「%s」→ 任务「%s」%s" % (self.engineering.get("name"), self.sc["title"],
                                         ("→ 会话 %s" % cid) if cid else "")

    def wait_parent(self, status="waiting", kind=None, timeout=300):
        """等父任务到指定状态；kind 给定时同时要求等待类型（decision/deliverable/question）。"""
        def ok():
            t = self.task(self.parent)
            if t["status"] != status:
                return None
            if not kind or t.get("waiting_kind") == kind:
                return t
            if status == "waiting" and kind == "decision":
                # 等的是路线图确认，却等成了别的（多半是编排器出计划失败后正常收束）——带上最后一条助手消息立即失败
                msg = self.get("/api/conversations/%s/messages" % t["conversation_id"])[-1]
                raise WaitAbort("父任务没有进入路线图确认（waiting_kind=%s）；最后一条消息：%s"
                                % (t.get("waiting_kind"), str(msg.get("content"))[:300]))
            return None
        return self.wait("父任务→%s%s" % (status, "·" + kind if kind else ""), ok, timeout)

    def try_post(self, path, body):
        """允许失败的人工动作（如运行不接受插话时如实记录、不中断录制）。"""
        code, obj, text = self.api.json("POST", path, body)
        return code, obj, text

    def wait_child(self, title, timeout=300):
        return self.wait("子任务「%s」落实" % title, lambda: self.child(self.parent, title), timeout)

    def settle(self, tid, title="", timeout=600):
        """等子任务落到等你/已完成/已取消且没有挂起的中断；途中的工具审批一律批准（人工放行）。"""
        deadline = time.time() + timeout
        while time.time() < deadline:
            t = self.task(tid)
            st = self.interrupt(t.get("conversation_id"))
            if st:
                if st.get("kind") == "approval":
                    self.approve(t["conversation_id"], st)
                    continue
                raise RunError("子任务「%s」出现脚本外的人工介入点：%s" % (title or t["title"], json.dumps(st, ensure_ascii=False)[:400]))
            if t["status"] in SETTLED:
                return t
            time.sleep(0.5)
        raise RunError("等待子任务「%s」了结超时" % title)

    def approve(self, cid, st):
        """批准一次工具调用。挂起事件先落、上一轮运行稍后才完全收束——这会儿恢复会撞上「会话忙」，
        所以等挂起状态真正清掉；没清就再发一次（批准本身幂等，只记一笔）。"""
        target = st.get("target_id")
        hold("%s-approval" % self.sc["id"], "会话 %s，待批工具 %s" % (cid, st.get("tool_name")))
        noted = False
        for _ in range(6):
            if not noted:
                self.note("批准工具调用：%s（%s）" % (st.get("tool_name"),
                                                    json.dumps(st.get("arguments"), ensure_ascii=False)[:140]))
                noted = True
            self.stream("/api/conversations/%s/resume" % cid, {"input": "approve"})
            until = time.time() + 8
            while time.time() < until:
                cur = self.interrupt(cid)
                if not cur or cur.get("target_id") != target:
                    return
                time.sleep(0.4)
            time.sleep(1.5)
        raise RunError("工具审批恢复没有生效（%s）：%s" % (st.get("tool_name"), json.dumps(self.interrupt(cid), ensure_ascii=False)[:300]))

    def confirm(self, tid, title=""):
        self.post("/api/tasks/%s/confirm" % tid, {})
        self.note("确认子任务「%s」交付" % title if title else "确认任务 %s 交付" % tid)

    def wait_conflict(self, cid, timeout=300):
        def pick():
            for c in self.get("/api/conversations/%s/conflicts" % cid):
                if c.get("state") == "suspended":
                    return c
            return None
        return self.wait("分歧裁决单", pick, timeout)

    def plan_nodes(self):
        d = self.get("/api/tasks/%s/children" % self.parent)
        return ["%d.%s %s（%s）" % (n.get("stage_no", 0), n.get("id"), n.get("title"), n.get("state")) for n in d.get("nodes") or []]

    def steer_when_gate(self, gate, tid, text):
        """等桩模型走到指定步骤停住，对运行中的子任务插话，再放行（插话未被受理时如实记录）。"""
        if self.rec.opts.discover:
            return
        self.rec.stub.wait_gate(gate)
        code, _, body = self.api.json("POST", "/api/tasks/%s/comments" % tid, {"content": text, "trigger": True})
        if 200 <= code < 300:
            self.note("对运行中的子任务插话：%s" % text)
        else:
            self.note("插话未被受理（HTTP %s %s）" % (code, str(body)[:160]))
        self.rec.stub.release(gate)

    def post_agent(self, agent):
        code, _, text = self.api.json("PUT", "/api/agents/%s" % agent["id"], agent)
        if code != 200:
            raise RunError("更新智能体 %s 失败：%s %s" % (agent["name"], code, text[:300]))

    def finish(self):
        """全部子任务了结后的整体确认。"""
        self.wait_parent("waiting", "deliverable")
        self.note("全部子任务了结，父任务转「等你·待确认交付」——整体确认")
        self.post("/api/tasks/%s/confirm" % self.parent, {})
        self.wait_parent("done")
        hold("%s-done" % self.sc["id"], self.hint())


def scenario_replay1(run):
    """命令行待办工具：预览卡修订、并行设计、运行中插话、滚动填实、命令审批、真实 go test。"""
    run.wait_parent("waiting", "decision")
    hold("r1-plan", run.hint())
    plan = run.task(run.parent)["plan"]
    testrun = plan["stages"][2]["subtasks"][0]
    testrun["acceptance"] = list(testrun.get("acceptance") or []) + ["测试报告附 go test 原始输出尾部"]
    res = run.post("/api/tasks/%s/plan/confirm" % run.parent, {"plan": plan})
    run.note("确认路线图（在预览卡给「测试执行」加了一条验收项）；首批并行启动 %s 个节点" % res.get("started"))
    design = run.wait_child("方案设计")
    testplan = run.wait_child("测试方案")
    run.steer_when_gate("r1-design-end", design["id"],
                        "【插话】方案设计请补充「数据文件并发写」的风险：两个进程同时写同一个 JSON 文件时后写覆盖先写，"
                        "并说明本期的缓解办法。")
    run.settle(design["id"]); run.settle(testplan["id"])
    run.confirm(design["id"], "方案设计"); run.confirm(testplan["id"], "测试方案")
    dev = run.wait_child("开发实现")
    run.settle(dev["id"])
    run.confirm(dev["id"], "开发实现")
    testrun = run.wait_child("测试执行")
    run.settle(testrun["id"])
    accept = run.wait_child("验收结论")
    run.note("测试阶段（免确认门）了结后编排器被唤醒，滚动填实留空的验收阶段：「验收结论」已落实")
    run.settle(accept["id"])
    run.confirm(accept["id"], "验收结论")
    run.finish()


def scenario_replay2(run):
    """配置热加载：打回路线图、评审分歧与裁决、暂停/恢复、打回重做。"""
    sc = run.sc
    run.wait_parent("waiting", "decision")
    hold("r2-plan", run.hint())
    run.post("/api/tasks/%s/plan/reject" % run.parent, {"content": sc["plan_reject_reason"]})
    run.note("打回路线图：" + sc["plan_reject_reason"])
    run.wait_parent("waiting", "decision")
    run.note("编排器按打回意见重出路线图（设计阶段新增「方案评审」节点）——确认路线图")
    run.post("/api/tasks/%s/plan/confirm" % run.parent, {})
    design = run.wait_child("方案设计")
    run.settle(design["id"]); run.confirm(design["id"], "方案设计")
    review = run.wait_child("方案评审")
    cid = run.task(review["id"])["conversation_id"]
    conflict = run.wait_conflict(cid)
    hold("r2-conflict", run.hint(cid))
    v = (conflict.get("verdicts") or [{}])[0]
    run.note("「方案评审」提交结构化评审（立场 disagree，反对要点 %d 条、替代方案 %d 条）——命中分歧规则，运行挂起"
             % (len(v.get("objections") or []), len(v.get("alternatives") or [])))
    run.stream("/api/conversations/%s/conflicts/%s/resolve" % (cid, conflict["id"]),
               {"adopt": "third", "third_text": sc["ruling"],
                "rationale": "两方意见各有可取：不引入第三方依赖，同时把生效口径写清楚。"})
    run.note("人工裁决：采用第三案——" + sc["ruling"])
    run.settle(review["id"]); run.confirm(review["id"], "方案评审")
    testplan = run.wait_child("测试方案")
    run.settle(testplan["id"]); run.confirm(testplan["id"], "测试方案")
    dev = run.wait_child("核心实现")
    run.rec.stub.wait_gate("r2-dev-pause")
    cid = run.task(dev["id"])["conversation_id"]
    run.post("/api/conversations/%s/pause" % cid, {}, want=(200,))
    run.note("暂停运行中的「核心实现」")
    run.rec.stub.release("r2-dev-pause")

    def paused():
        c = run.conv(cid)
        return c if c.get("pause_state") else None
    state = run.wait("会话进入暂停态", paused)["pause_state"]
    hold("r2-paused", run.hint(cid))
    run.note("运行已在安全点收束并落 checkpoint（pause_state=%s）——恢复运行" % state)
    run.stream("/api/conversations/%s/unpause" % cid, {})
    run.settle(dev["id"])
    run.stream("/api/tasks/%s/reject" % dev["id"], {
        "content": "【打回】核心实现缺少并发读写场景的单测：一个协程组持续改配置、另一组持续读时，读到的配置必须始终完整。"
                   "请补上这条用例并重新跑 go test 后交付。"})
    run.note("打回「核心实现」交付：要求补并发读写单测后重新交付")
    run.settle(dev["id"])
    run.confirm(dev["id"], "核心实现")
    testrun = run.wait_child("测试执行")
    run.settle(testrun["id"])
    accept = run.wait_child("验收结论")
    run.settle(accept["id"])
    run.confirm(accept["id"], "验收结论")
    run.finish()


def prepare_replay3(run):
    """第二套平台实例上放「报表导出专家」并经 A2A 暴露；主实例注册连接器、组建团队。"""
    sc = run.sc
    ext = run.rec.instance_b
    ext_api(ext, "POST", "/api/model-connections", {"name": "stub", "conn_type": "chat", "protocol": "openai_compat",
                                                 "base_url": "http://127.0.0.1:%d" % run.rec.stub_port, "model_name": "stub",
                                                 "api_key": "stub-key", "enabled": True, "is_default": True})
    expert = ext_api(ext, "POST", "/api/agents", {"name": sc["external"]["agent_name"],
                                               "description": "外部团队的 CSV 导出专家（经 A2A 协议受理委派）",
                                               "instruction": run.rec.scripts.EXTERNAL_EXPERT_INSTRUCTION})
    card = ext_api(ext, "GET", "/api/a2a/agents/%s/.well-known/agent-card.json" % expert["id"])
    conn = run.post("/api/connectors", {"kind": "a2a", "name": "csv-exporter",
                                        "description": "外部团队的报表导出专家（A2A %s）" % (card.get("protocolVersion") or "1.0"),
                                        "config": {"url": "%s/api/a2a/agents/%s" % (ext.base, expert["id"])}})
    run.rec.stub.a2a_prefix = conn["name"]
    dev = dict(run.agents["软件开发"])
    dev["connectors"] = list(dev.get("connectors") or []) + [conn["id"]]
    run.post_agent(dev)
    run.agents["软件开发"] = dev
    team_cfg = sc["team"]
    # 团队节点在团队绑定的目录里执行（团队自带执行环境）——这里绑定到父任务的代码仓，产物与其它节点同处
    team = run.post("/api/projects", {"name": team_cfg["name"], "local_dir": run.repo_dir})
    members = [{"agent_id": run.agents[team_cfg["coordinator"]]["id"], "role": "coordinator"}]
    members += [{"agent_id": run.agents[m]["id"], "role": "member"} for m in team_cfg["members"]]
    run.api.json("PUT", "/api/projects/%s/agents" % team["id"], members)
    run.note("接入配置：A2A 连接器「%s」注册成功（对第二套实例真握手取到卡片）；团队「%s」＝%s（协调者）＋%s，"
             "协调者把外部专家作为 A2A 外部成员" % (conn["name"], team_cfg["name"], team_cfg["coordinator"],
                                         "、".join(team_cfg["members"])))


def scenario_replay3(run):
    """导出 CSV 报表：团队任务经 A2A 委派外部专家、取消上游后受阻节点的人工处置。"""
    team_cfg = run.sc["team"]
    run.wait_parent("waiting", "decision")
    run.post("/api/tasks/%s/plan/confirm" % run.parent, {})
    run.note("确认路线图（「导出核心实现」派给团队「%s」）" % team_cfg["name"])
    design = run.wait_child("导出接口设计")
    run.settle(design["id"]); run.confirm(design["id"], "导出接口设计")
    core = run.wait_child("导出核心实现")
    sample = run.wait_child("样例数据生成")
    run.settle(sample["id"])
    run.post("/api/tasks/%s/cancel" % sample["id"], {})
    run.note("取消「样例数据生成」（数据面板已有内置演示数据，这个节点多余）")
    run.settle(core["id"])

    def blocked():
        n = run.node(run.parent, "export_test")
        return n if n and n.get("state") == "blocked" else None
    node = run.wait("「导出用例编写」变为受阻", blocked)
    run.wait_parent("waiting", "question")
    hold("r3-blocked", run.hint())
    run.note("「导出用例编写」因依赖被取消而受阻，父任务转「等你·等回答」——处置：仍然启动")
    run.post("/api/tasks/%s/plan/nodes/%s/resolve" % (run.parent, node["id"]), {"action": "launch"})
    run.confirm(core["id"], "导出核心实现")
    test = run.wait_child("导出用例编写")
    run.settle(test["id"])
    run.confirm(test["id"], "导出用例编写")
    accept = run.wait_child("验收结论")
    run.settle(accept["id"])
    run.confirm(accept["id"], "验收结论")
    run.finish()


SCENARIO_PREPARE = {"replay3": prepare_replay3}
SCENARIO_RUNNERS = {"replay1": scenario_replay1, "replay2": scenario_replay2, "replay3": scenario_replay3}


def ext_api(inst, method, path, body=None):
    code, obj, text = inst.api.json(method, path, body)
    if code not in (200, 201):
        raise RunError("外部实例 %s %s -> %s %s" % (method, path, code, text[:300]))
    return obj


class Recorder:
    def __init__(self, opts):
        self.opts = opts
        self.scripts = importlib.import_module("replay_scripts")
        self.repo = os.path.abspath(os.path.join(HERE, "..", ".."))
        self.work = os.path.abspath(opts.work)
        self.out = os.path.abspath(opts.out) if opts.out else None
        self.stub_port = opts.port - 1
        self.port = opts.port
        self.stub = None
        self.instance_b = None
        self.manifest = []

    def log(self, line):
        print(line)
        sys.stdout.flush()

    def build(self):
        exe = os.path.join(self.work, "backend.exe")
        if not os.path.exists(exe) or self.opts.build:
            self.log("== 构建后端二进制")
            os.makedirs(self.work, exist_ok=True)
            r = subprocess.run(["go", "build", "-o", exe, "./cmd/backend"], cwd=os.path.join(self.repo, "backend"))
            if r.returncode != 0:
                raise RunError("后端构建失败")
        return exe

    def seed_starters(self, root):
        """把三个场景的起始代码（replay_scripts 各场景的 seed——录制时写进工作目录的那几份）导出到
        root/<场景目录>/：给评委用真实模型复现演示需求时当父任务的工作目录。不启动后端、不调模型。"""
        root = os.path.abspath(root)
        for sc in self.scripts.SCENARIOS:
            d = os.path.join(root, sc["starter_dir"])
            if os.path.exists(d):
                raise RunError("起始代码目录已存在，不覆盖：%s" % d)
            os.makedirs(d)
            for rel, content in sc["seed"].items():
                p = os.path.join(d, *rel.split("/"))
                os.makedirs(os.path.dirname(p), exist_ok=True)
                with open(p, "w", encoding="utf-8", newline="\n") as f:
                    f.write(content)
            self.log("   %s/  ← %s《%s》：%s" % (sc["starter_dir"], sc["id"], sc["title"], "、".join(sorted(sc["seed"]))))
        self.log("== 起始代码已导出：%s" % root)

    @staticmethod
    def test_counts(replay):
        """从回放事件里取 test_report_parse 的真实计数（total, passed, failed）；没有返回 None。"""
        for ev in replay.get("events") or []:
            data = ev.get("data")
            if isinstance(data, str):
                try:
                    data = json.loads(data)
                except ValueError:
                    data = {}
            if not isinstance(data, dict):
                continue
            if ev.get("type") != "tool.result" or not str(data.get("tool_name", "")).endswith("test_report_parse"):
                continue
            outer = _result_json(data.get("content"))
            inner = _result_json(outer.get("content", [{}])[0].get("text", "")) if isinstance(outer, dict) else None
            if isinstance(inner, dict) and "total" in inner:
                return int(inner.get("total", 0)), int(inner.get("passed", 0)), int(inner.get("failed", 0))
        return None

    @staticmethod
    def failed_commands(replay):
        """回放里非零退出的 run_command（命令尾部）；没有返回空列表。"""
        out = []
        for ev in replay.get("events") or []:
            data = ev.get("data")
            if isinstance(data, str):
                try:
                    data = json.loads(data)
                except ValueError:
                    continue
            if ev.get("type") != "tool.result" or not isinstance(data, dict) or data.get("tool_name") != "run_command":
                continue
            body = _output(data.get("content"))
            if re.search(r"\[exit code:\s*[1-9]", body):
                out.append(body.splitlines()[0][:60])
        return out

    @staticmethod
    def artifacts(root):
        out = []
        for dp, dns, fs in os.walk(root):
            dns[:] = [d for d in dns if d not in (".ontoagents", ".git")]
            for f in fs:
                out.append(os.path.relpath(os.path.join(dp, f), root).replace("\\", "/"))
        return sorted(out)

    def record(self, sc, exe):
        self.stub.current = sc
        self.stub.fired = {"r1-design-end", "r2-dev-pause"} if self.opts.discover else set()
        self.stub.a2a_prefix = ""
        self.stub.seen_tools = {}
        shutil.rmtree(os.path.join(self.work, sc["id"]), ignore_errors=True)
        root = os.path.join(self.work, sc["id"], "instance-a")
        web_dist = os.path.join(self.repo, "web", "dist")
        inst = Instance("A-" + sc["id"], exe, root, self.port, self.port - 2, web_dist)
        run = None
        try:
            inst.start()
            run = Run(self, inst, sc)
            run.seed()
            if sc["id"] in SCENARIO_PREPARE:
                self.instance_b = Instance("B-" + sc["id"], exe, os.path.join(self.work, sc["id"], "instance-b"),
                                           self.port + 10, self.port + 8, web_dist)
                self.instance_b.start()
                SCENARIO_PREPARE[sc["id"]](run)
            self.log("== 录制 %s《%s》（父任务 %s）" % (sc["id"], sc["title"], run.new_parent()))
            SCENARIO_RUNNERS[sc["id"]](run)
            t = run.task(run.parent)
            code, raw = inst.api.call("GET", "/api/tasks/%s/process/export" % run.parent, timeout=60)
            if code != 200:
                raise RunError("回放导出失败：%s %s" % (code, raw[:300].decode("utf-8", "replace")))
            replay = json.loads(raw.decode("utf-8"))
            if replay.get("format") != "ontoagents-replay" or not replay.get("events"):
                raise RunError("回放信封不符：%s" % json.dumps({k: replay.get(k) for k in ("format", "format_version")}))
            os.makedirs(self.out, exist_ok=True)
            dest = os.path.join(self.out, sc["file"])
            # 真实性闸：回放里的 go test 结果必须是有用例且全部通过，否则不作为交付回放导出
            counts = self.test_counts(replay)
            if counts is None:
                raise RunError("回放里找不到测试结果解析（test_report_parse），不能作为交付回放")
            if counts[2] != 0 or counts[0] == 0:
                raise RunError("回放里的真实 go test 未通过（total=%d passed=%d failed=%d），不能作为交付回放" % counts)
            failed_cmds = Recorder.failed_commands(replay)
            if failed_cmds:
                raise RunError("回放里有非零退出的命令（%s），不能作为交付回放" % "；".join(failed_cmds))
            os.makedirs(self.out, exist_ok=True)
            dest = os.path.join(self.out, sc["file"])
            with open(dest, "wb") as f:
                f.write(raw)
            types = {}
            for ev in replay["events"]:
                types[ev.get("type")] = types.get(ev.get("type"), 0) + 1
            nodes = [{"stage": n.get("stage_no"), "id": n.get("id"), "title": n.get("title"),
                      "state": n.get("state"), "assignee": n.get("assignee_id")} for n in run.get(
                "/api/tasks/%s/children" % run.parent).get("nodes") or []]
            self.manifest.append({
                "file": sc["file"], "title": sc["title"], "requirement": sc["description"],
                "parent_task_id": run.parent, "status": t["status"], "nodes": nodes,
                "interventions": run.notes, "event_count": len(replay["events"]), "event_types": types,
                "fidelity": replay.get("fidelity"), "artifacts": self.artifacts(run.repo_dir),
            })
            self.log("   回放已导出：%s（%d 个事件，%d 个节点，父任务状态 %s）" % (
                dest, len(replay["events"]), len(nodes), t["status"]))
            self.log("   工作目录产物：" + ", ".join(self.manifest[-1]["artifacts"]))
        except RunError as e:
            self.log("录制失败：%s" % e)
            self.dump_debug(inst, run)
            raise
        finally:
            if run:
                for st in run.streams:
                    st.done.wait(5)
            if self.instance_b:
                self.instance_b.stop()
                self.instance_b = None
            inst.stop()

    def dump_debug(self, inst, run):
        if inst.api.trace:
            self.log("---- REST 断连记录（方法 / 路径 / 断在哪个阶段 / 异常）----")
            for row in inst.api.trace[-12:]:
                self.log("  %s %s | %s | %s" % row)
        log = os.path.join(inst.root, "backend.log")
        if os.path.exists(log):
            with open(log, "rb") as f:
                tail = f.read()[-3500:].decode("utf-8", "replace")
            self.log("---- backend.log 尾部 ----\n" + tail)
        rl = os.path.join(self.work, "stub", "requests.log")
        if os.path.exists(rl):
            with open(rl, encoding="utf-8") as f:
                self.log("---- 桩模型最近请求 ----\n" + "".join(f.readlines()[-14:]))
        if run and getattr(run, "parent", None):
            try:
                self.log("---- 节点状态 ----\n" + "\n".join(run.plan_nodes()))
            except Exception as e:  # noqa: BLE001
                self.log("（节点状态取不到：%r）" % (e,))

    def run(self):
        if self.opts.seed_starters:
            self.seed_starters(self.opts.seed_starters)
            return
        exe = self.build()
        self.stub = start_stub(self.stub_port, os.path.join(self.work, "stub"))
        want = [self.opts.only] if self.opts.only else [s["id"] for s in self.scripts.SCENARIOS]
        for sc in self.scripts.SCENARIOS:
            if sc["id"] in want:
                self.record(sc, exe)
        if self.manifest and not self.opts.discover:
            with open(os.path.join(self.out, "replay-manifest.json"), "w", encoding="utf-8", newline="\n") as f:
                json.dump({"format": "ontoagents-replay-manifest",
                           "recorded_with": "确定性桩模型驱动真实后端录制（record_replays.py）",
                           "replays": self.manifest}, f, ensure_ascii=False, indent=2)
            self.log("== 清单已写入：%s" % os.path.join(self.out, "replay-manifest.json"))
        if self.opts.discover and self.stub.seen_tools:
            self.log("---- 各步骤请求装配到的工具 ----")
            for k, tools in self.stub.seen_tools.items():
                self.log("  %s\n      %s" % (k, ", ".join(tools)))


def main():
    ap = argparse.ArgumentParser(description="三个典型需求场景的回放录制器")
    ap.add_argument("--out", help="回放文件输出目录（--seed-starters 模式下可省）")
    ap.add_argument("--work", default=os.path.join(os.environ.get("TEMP", "."), "ontoagents-replay"),
                    help="工作目录（隔离实例与代码仓）")
    ap.add_argument("--only", choices=["replay1", "replay2", "replay3"], help="只录一个场景")
    ap.add_argument("--port", type=int, default=8129, help="主实例端口（桩模型=port-1，插件=port-2，外部实例=port+10）")
    ap.add_argument("--build", action="store_true", help="强制重新构建后端")
    ap.add_argument("--discover", action="store_true", help="探测模式：人工介入点不停顿，末尾打印装配到的工具清单")
    ap.add_argument("--seed-starters", metavar="DIR",
                    help="不启动后端、不录制：把三个场景的起始代码导出到 DIR/<场景目录>/（真实模型复现用的工作目录）")
    opts = ap.parse_args()
    if not opts.out and not opts.seed_starters:
        ap.error("须指定 --out <输出目录>（录制）或 --seed-starters <目录>（只导出起始代码）")
    rec = Recorder(opts)
    try:
        rec.run()
    except RunError:
        sys.exit(1)


if __name__ == "__main__":
    main()
