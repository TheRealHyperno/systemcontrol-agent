package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/TheRealHyperno/systemc/internal/llm"
)

// ── run_shell ────────────────────────────────────────────────────────────────

// ShellTool runs shell commands in the workspace. On Unix it uses a PTY so
// interactive programs behave; on Windows a plain piped subprocess.
type ShellTool struct {
	timeout time.Duration
	cap     int
}

// NewShellTool builds the shell tool from config limits.
func NewShellTool(timeoutSeconds, outputCap int) *ShellTool {
	return &ShellTool{
		timeout: time.Duration(timeoutSeconds) * time.Second,
		cap:     outputCap,
	}
}

func (s *ShellTool) Name() string { return "run_shell" }

func (s *ShellTool) Policy() string { return PolicyGate }

func (s *ShellTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name: "run_shell",
		Description: "Run a shell command in the agent's workspace. Returns {stdout, exit_code, cwd}. " +
			"Destructive commands need owner approval first. For long jobs, redirect output to a file and " +
			"background it, then read the log later. Chain with && so failures stop the chain.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "The shell command to run"},
			},
			"required": []string{"command"},
		},
	}
}

func (s *ShellTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	command, _ := args["command"].(string)
	if strings.TrimSpace(command) == "" {
		return nil, fmt.Errorf("command is required")
	}
	return s.run(ctx, command, tc, false)
}

// run executes a command with the platform-appropriate mechanism.
func (s *ShellTool) run(ctx context.Context, command string, tc *ToolContext, elevated bool) (any, error) {
	if runtime.GOOS == "windows" {
		return s.runWindows(ctx, command, tc)
	}
	return s.runUnix(ctx, command, tc, elevated)
}

// runUnix runs the command under a PTY (interactive programs work, colour
// output preserved), with a hard timeout that kills the process group.
func (s *ShellTool) runUnix(ctx context.Context, command string, tc *ToolContext, elevated bool) (any, error) {
	shell := os.Getenv("SHELL")
	if shell == "" || strings.Contains(shell, "fish") || strings.Contains(shell, "zsh") {
		shell = "/bin/bash"
	}
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}

	argv := []string{shell, "-c", command}
	if elevated {
		argv = append([]string{"sudo", "-n", "--"}, argv...)
	} else if tc.Cfg.Agent.RunAsUser != "" {
		if os.Getuid() == 0 {
			argv = append([]string{"runuser", "-u", tc.Cfg.Agent.RunAsUser, "--"}, argv...)
		} else {
			argv = append([]string{"sudo", "-n", "-u", tc.Cfg.Agent.RunAsUser, "-H", "--"}, argv...)
		}
	}

	pty, tty, err := openPTY()
	if err != nil {
		// No PTY available (unusual): fall back to pipes.
		return s.runPlain(ctx, argv, tc)
	}
	defer pty.Close()
	tty.Close()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = tty
	cmd.Stdout = tty
	cmd.Stderr = tty
	cmd.Dir = tc.Workdir
	cmd.Env = shellEnv(tc.Workdir)
	cmd.SysProcAttr = setSessionID()
	if err := cmd.Start(); err != nil {
		return map[string]any{"stdout": "", "exit_code": -1, "error": err.Error(), "cwd": tc.Workdir}, nil
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	output := make([]byte, 0, 8192)
	buf := make([]byte, 4096)
	deadline := time.After(s.timeout)
	for {
		select {
		case err := <-done:
			return shellResult(cleanOutput(output, s.cap), exitCode(err), tc.Workdir, ""), nil
		case <-deadline:
			killGroup(cmd)
			return shellResult(cleanOutput(output, s.cap), -1, tc.Workdir,
				fmt.Sprintf("timed out after %ds", int(s.timeout.Seconds()))), nil
		case <-ctx.Done():
			killGroup(cmd)
			return shellResult(cleanOutput(output, s.cap), -1, tc.Workdir, "turn cancelled"), nil
		default:
			n, readErr := pty.Read(buf)
			if n > 0 {
				output = append(output, buf[:n]...)
			}
			if readErr != nil {
				// PTY closed: the process is exiting; wait briefly for the exit code.
				select {
				case err := <-done:
					return shellResult(cleanOutput(output, s.cap), exitCode(err), tc.Workdir, ""), nil
				case <-time.After(2 * time.Second):
					killGroup(cmd)
					return shellResult(cleanOutput(output, s.cap), -1, tc.Workdir, "pty closed before exit"), nil
				}
			}
		}
	}
}

// runPlain is the no-PTY fallback (and the Windows path).
func (s *ShellTool) runPlain(ctx context.Context, argv []string, tc *ToolContext) (any, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = tc.Workdir
	cmd.Env = shellEnv(tc.Workdir)
	out, err := cmd.CombinedOutput()
	return shellResult(cleanOutput(out, s.cap), exitCode(err), tc.Workdir, ""), nil
}

// runWindows uses a piped subprocess; taskkill trees on timeout are handled
// by CommandContext cancellation.
func (s *ShellTool) runWindows(ctx context.Context, command string, tc *ToolContext) (any, error) {
	argv := []string{"powershell", "-NoProfile", "-NonInteractive", "-Command", command}
	if _, err := exec.LookPath("pwsh"); err == nil {
		argv[0] = "pwsh"
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = tc.Workdir
	cmd.Env = shellEnv(tc.Workdir)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return shellResult(cleanOutput(out, s.cap), -1, tc.Workdir,
			fmt.Sprintf("timed out after %ds", int(s.timeout.Seconds()))), nil
	}
	return shellResult(cleanOutput(out, s.cap), exitCode(err), tc.Workdir, ""), nil
}

func shellEnv(workdir string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, e := range env {
		if strings.HasPrefix(e, "HOME=") || strings.HasPrefix(e, "PWD=") {
			continue
		}
		out = append(out, e)
	}
	out = append(out, "HOME="+workdir, "PWD="+workdir)
	return out
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

func shellResult(stdout string, code int, cwd, errMsg string) map[string]any {
	out := map[string]any{"stdout": stdout, "exit_code": code, "cwd": cwd}
	if errMsg != "" {
		out["error"] = errMsg
	}
	return out
}

// cleanOutput strips ANSI escapes, normalises newlines, caps length.
func cleanOutput(raw []byte, cap int) string {
	text := string(raw)
	// ANSI CSI sequences + OSC sequences
	ansi := ansiRe.ReplaceAllString(text, "")
	ansi = oscRe.ReplaceAllString(ansi, "")
	ansi = strings.ReplaceAll(ansi, "\r\n", "\n")
	ansi = strings.ReplaceAll(ansi, "\r", "\n")
	if cap > 0 && len(ansi) > cap {
		half := cap / 2
		ansi = ansiiTruncate(ansi, half)
	}
	return strings.TrimSpace(ansi)
}

func ansiiTruncate(text string, half int) string {
	return text[:half] + "\n... [truncated] ...\n" + text[len(text)-half:]
}

// ── run_shell_elevated ───────────────────────────────────────────────────────

// ElevatedTool runs commands with sudo; policy-layer always asks.
type ElevatedTool struct {
	shell *ShellTool
}

// NewElevatedTool wraps the shell tool for root commands.
func NewElevatedTool(shell *ShellTool) *ElevatedTool { return &ElevatedTool{shell: shell} }

func (e *ElevatedTool) Name() string { return "run_shell_elevated" }

func (e *ElevatedTool) Policy() string { return PolicyAsk }

func (e *ElevatedTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name: "run_shell_elevated",
		Description: "Run a shell command as root via sudo. ALWAYS requires owner approval. " +
			"Use only when a normal run_shell fails with a permissions error. Returns {stdout, exit_code, cwd}.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "The command to run as root"},
			},
			"required": []string{"command"},
		},
	}
}

func (e *ElevatedTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	command, _ := args["command"].(string)
	if strings.TrimSpace(command) == "" {
		return nil, fmt.Errorf("command is required")
	}
	// Passwordless sudo is required; probe cheaply instead of hanging.
	if os.Getuid() != 0 {
		probe := exec.Command("sudo", "-n", "true")
		if err := probe.Run(); err != nil {
			return map[string]any{
				"stdout": "", "exit_code": -1, "cwd": tc.Workdir,
				"error": "this account has no passwordless sudo rule; elevated commands are unavailable",
			}, nil
		}
	}
	return e.shell.run(ctx, command, tc, true)
}

// ── run_python ───────────────────────────────────────────────────────────────

// PythonTool runs Python snippets with the bot's interpreter, in the
// workspace. Goes through the classifier like run_shell (v2 bypass fixed).
type PythonTool struct {
	timeout time.Duration
	cap     int
}

// NewPythonTool builds the python tool.
func NewPythonTool(timeoutSeconds, outputCap int) *PythonTool {
	return &PythonTool{
		timeout: time.Duration(timeoutSeconds) * time.Second,
		cap:     outputCap,
	}
}

func (p *PythonTool) Name() string { return "run_python" }

func (p *PythonTool) Policy() string { return PolicyGate }

func (p *PythonTool) Schema() llm.ToolSchema {
	return llm.ToolSchema{
		Name: "run_python",
		Description: "Run a Python snippet with the bot's own interpreter in the workspace. " +
			"Prefer this over run_shell for more than a couple of lines. Code that uses subprocess, " +
			"deletes files or changes permissions needs owner approval first. Returns {stdout, exit_code, cwd}.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{"type": "string", "description": "The Python source to run"},
			},
			"required": []string{"code"},
		},
	}
}

func (p *PythonTool) Exec(ctx context.Context, args map[string]any, tc *ToolContext) (any, error) {
	code, _ := args["code"].(string)
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("code is required")
	}
	tmp, err := os.CreateTemp(tc.Workdir, "systemc-snippet-*.py")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	if _, err := tmp.WriteString(code); err != nil {
		tmp.Close()
		return nil, err
	}
	tmp.Close()

	cctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, pythonInterpreter(), path)
	cmd.Dir = tc.Workdir
	cmd.Env = shellEnv(tc.Workdir)
	out, err := cmd.CombinedOutput()
	if cctx.Err() != nil {
		return shellResult(cleanOutput(out, p.cap), -1, tc.Workdir,
			fmt.Sprintf("timed out after %ds", int(p.timeout.Seconds()))), nil
	}
	return shellResult(cleanOutput(out, p.cap), exitCode(err), tc.Workdir, ""), nil
}

func pythonInterpreter() string {
	if custom := os.Getenv("SYSTEMC_PYTHON"); custom != "" {
		return custom
	}
	return pythonExe
}
