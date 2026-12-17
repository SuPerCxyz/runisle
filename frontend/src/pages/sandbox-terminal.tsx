import { useEffect, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useMutation } from "@tanstack/react-query";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { ActionDialog } from "@/components/action-dialog";
import { Empty, ErrorPanel, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { ApiError, newIdempotencyKey, resource, type Operation } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { GuestTerminalChannel, terminalAccessDenied, terminalWriteRejected, type TerminalView } from "@/lib/guest-terminal";
import { useOperation } from "./operations";

export default function SandboxTerminal({ sandboxPath, supported, ready }: {
  sandboxPath: string; supported?: boolean; ready: boolean;
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [params, setParams] = useSearchParams();
  const terminalID = params.get("pty") ?? "";
  const key = useRef("");
  const canOperate = actor.role !== "viewer";
  const path = sandboxPath + "/ptys";
  const title = t("Guest 终端", "Guest terminal");
  const open = useMutation({
    mutationFn: async () => {
      key.current ||= newIdempotencyKey();
      return api.writeWithKey<TerminalView>("POST", path, key.current,
        { executable: "/bin/sh", args: ["-i"], working_dir: ".", rows: 24, cols: 80 }, AbortSignal.timeout(10_000));
    },
    onError: (error) => {
      if (terminalWriteRejected(error)) key.current = "";
    },
  });

  function select(id: string) {
    setParams((previous) => {
      const next = new URLSearchParams(previous);
      if (id) next.set("pty", id);
      else next.delete("pty");
      return next;
    }, { replace: true, preventScrollReset: true });
  }

  if (terminalID) {
    return <TerminalSession key={terminalID} title={title} path={`${path}/${encodeURIComponent(terminalID)}`}
      canWrite={canOperate && ready && supported === true} canClose={canOperate} onDismiss={() => select("")} />;
  }
  return <Section title={title} action={canOperate && supported && <Button type="button" disabled={!ready || open.isPending}
    onClick={() => open.mutate(undefined, { onSuccess: (view) => { key.current = ""; select(view.pty_id); } })}>
    {open.isPending ? t("正在打开…", "Opening…") : t("打开终端", "Open terminal")}
  </Button>}>
    {open.error ? <ErrorPanel error={open.error} /> : <Empty>{!canOperate
      ? t("此账户没有终端执行权限。", "This account cannot run a terminal.")
      : supported === false ? t("当前 Guest 未提供终端能力。", "This Guest does not provide terminal access.")
      : !ready || supported === undefined ? t("等待 Guest 与工作副本就绪。", "Waiting for the Guest and workspace to be ready.")
      : t("在 Guest 的工作副本中打开交互式 Shell。", "Open an interactive shell in the Guest workspace.")}</Empty>}
  </Section>;
}

function TerminalSession({ title, path, canWrite, canClose, onDismiss }: {
  title: string; path: string; canWrite: boolean; canClose: boolean; onDismiss: () => void;
}) {
  const { api } = useApi();
  const { t } = usePreferences();
  const screen = useRef<HTMLDivElement>(null);
  const terminal = useRef<Terminal | null>(null);
  const channel = useRef<GuestTerminalChannel | null>(null);
  const closeKey = useRef("");
  const [state, setState] = useState<TerminalView["state"]>();
  const [eof, setEOF] = useState(false);
  const [truncated, setTruncated] = useState(false);
  const [error, setError] = useState<unknown>();
  const [inputDropped, setInputDropped] = useState(false);
  const close = useMutation({
    mutationFn: () => {
      closeKey.current ||= newIdempotencyKey();
      return api.writeWithKey<Operation>("DELETE", path, closeKey.current, undefined, AbortSignal.timeout(8000));
    },
    onError: (problem) => {
      if (terminalWriteRejected(problem)) closeKey.current = "";
    },
    onSuccess: () => channel.current?.start(),
  });
  const operationID = close.data?.operation_id ?? "";
  const operation = useOperation(operationID);
  const closing = close.isPending || !!operationID;
  const acceptsInput = canWrite && !closing && state === "running" && !eof;
  const inputLabel = t("终端输入", "Terminal input");

  useEffect(() => {
    const element = screen.current;
    if (!element) return;
    const xterm = new Terminal({
      cursorBlink: false, disableStdin: true, scrollback: 500, screenReaderMode: true,
      fontFamily: '"IBM Plex Mono", ui-monospace, SFMono-Regular, Consolas, monospace', fontSize: 13,
      theme: { background: "#14233b", foreground: "#dee8f9", cursor: "#aebdff", selectionBackground: "#354763" },
      linkHandler: { activate() {} },
    });
    const fit = new FitAddon();
    xterm.loadAddon(fit);
    xterm.open(element);
    terminal.current = xterm;
    const connection = new GuestTerminalChannel(api, path, {
      output: (bytes, lost) => {
        if (lost) xterm.reset();
        if (bytes.length) xterm.write(bytes);
      },
      status: (value, ended, lost) => {
        setState(value);
        setEOF(ended);
        if (lost) setTruncated(true);
        setError(undefined);
      },
      failure: (problem, discarded) => {
        xterm.options.disableStdin = true;
        if (terminalAccessDenied(problem)) xterm.reset();
        if (discarded) setInputDropped(true);
        setError(problem);
      },
      overflow: () => setInputDropped(true),
    });
    channel.current = connection;
    const textEncoder = new TextEncoder();
    const text = xterm.onData((value) => connection.write(textEncoder.encode(value)));
    const binary = xterm.onBinary((value) => connection.write(Uint8Array.from(value, (character) => character.charCodeAt(0))));
    const fitObserver = new ResizeObserver(() => {
      const dimensions = fit.proposeDimensions();
      if (!dimensions) return;
      const cols = Math.min(dimensions.cols, 1000);
      const rows = Math.min(dimensions.rows, 1000);
      if (xterm.cols !== cols || xterm.rows !== rows) xterm.resize(cols, rows);
      connection.resize({ rows, cols });
    });
    fitObserver.observe(element);
    connection.start();
    return () => {
      connection.stop();
      fitObserver.disconnect();
      text.dispose();
      binary.dispose();
      xterm.dispose();
      terminal.current = null;
      channel.current = null;
    };
  }, [api, path]);

  useEffect(() => {
    if (terminal.current?.textarea) terminal.current.textarea.setAttribute("aria-label", inputLabel);
  }, [api, path, inputLabel]);

  useEffect(() => {
    channel.current?.allowInput(acceptsInput);
    const xterm = terminal.current;
    if (xterm) xterm.options.disableStdin = !acceptsInput || !!error;
  }, [api, path, acceptsInput, error]);

  const unavailable = terminalAccessDenied(error);
  const uncertain = error instanceof ApiError && error.status === 409 && error.code === "PTY_INPUT_PENDING";
  return <Section title={title} action={<>
    {state ? <State value={state} /> : !error && <span role="status">{t("正在连接…", "Connecting…")}</span>}
    {canClose && state && !eof && !unavailable && <ActionDialog variant="outline" disabled={closing}
      trigger={t("关闭终端", "Close terminal")} title={t("关闭终端", "Close terminal")}
      description={t("结束这个 Guest 终端及其启动的进程。", "End this Guest terminal and the processes it started.")}
      onSubmit={async () => { await close.mutateAsync(); }} />}
    {(eof || unavailable || !state && !!error) && <Button type="button" variant="outline" onClick={onDismiss}>
      {t("返回终端入口", "Return to terminal setup")}
    </Button>}
  </>}>
    <div className="grid min-w-0 gap-3">
      <div className="overflow-hidden rounded-lg bg-[#14233b] p-2.5 focus-within:ring-2 focus-within:ring-ring">
        <div ref={screen} role="region" aria-label={title} className="h-[17rem] min-w-0 sm:h-[23rem]" />
      </div>
      {error != null && <ErrorPanel error={error} retry={unavailable || uncertain ? undefined : () => channel.current?.start()} />}
      {truncated && <p className="text-sm text-muted-foreground">{t("输出可能超过保留上限，或在断开期间未记录。", "Output may have exceeded the retention limit or been missed while disconnected.")}</p>}
      {uncertain && <p role="status" className="text-sm text-destructive">{t("无法确认最后一次输入。请先关闭此终端，再检查命令效果。", "The last input is unconfirmed. Close this terminal and check whether the command took effect.")}</p>}
      {inputDropped && !uncertain && <p role="status" className="text-sm text-destructive">{t("有输入未确认。检查终端输出后再输入。", "Some input was unacknowledged. Check the terminal output before entering it again.")}</p>}
      {operationID && <div className="flex flex-wrap items-center gap-2 text-sm">
        <Link className="console-link" to={resource("operations", operationID)}>{t("终端关闭操作", "Terminal close operation")}</Link>
        {operation.data && <State value={operation.data.state} />}
        {operation.error && <ErrorPanel error={operation.error} retry={() => void operation.refetch()} />}
        {operation.data?.error_message && <span role="alert" className="text-destructive">{operation.data.error_message}</span>}
      </div>}
    </div>
  </Section>;
}
