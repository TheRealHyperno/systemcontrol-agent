// Package approvals decides when a tool call needs the owner's yes/no, and
// collects that answer from whichever surface answers first (Discord
// reaction, Stoat reply, web panel, TUI, CLI prompt).
//
// v2's flaw is fixed here: the gate is per-tool policy plus a destructive
// classifier, and run_python goes through the same gate as run_shell — in v2
// a Python one-liner (os.system("rm -rf …")) needed no approval at all.
package approvals

import (
	"os"
	"regexp"
	"strings"
)

// v2's destructive-command list, extended. A token match at the start of a
// pipeline segment counts; "echo rm done" does not.
var defaultApprovalCommands = []string{
	// destruction
	"rm", "rmdir", "shred", "mkfs", "fdisk", "parted", "wipefs", "dd",
	// power / session
	"shutdown", "reboot", "halt", "poweroff", "logout", "exit",
	// privilege
	"sudo", "su", "doas", "pkexec", "runuser",
	// packages
	"pip", "pip3", "apt", "apt-get", "aptitude", "dpkg", "snap", "flatpak",
	"npm", "yarn", "pnpm", "bun", "cargo", "gem", "brew",
	// system control
	"systemctl", "service", "iptables", "ip6tables", "ufw", "nft",
	"kill", "killall", "pkill", "chown", "chmod", "mount", "umount",
	"crontab", "useradd", "userdel", "usermod", "passwd",
	// windows / powershell
	"del", "erase", "format", "diskpart", "cipher",
	"remove-item", "clear-disk", "stop-computer", "restart-computer",
	"reg", "taskkill", "net",
}

var pipeToShell = regexp.MustCompile(`\|\s*(ba)?sh\b|\|\s*(iex|invoke-expression)\b|\|\s*sudo\b`)

// Classifier rates shell commands, Python snippets and file writes.
type Classifier struct {
	commands   []string
	segmentAny *regexp.Regexp
}

// NewClassifier builds a classifier from a command-token list (nil = defaults).
func NewClassifier(commands []string) *Classifier {
	if len(commands) == 0 {
		commands = defaultApprovalCommands
	}
	alt := ""
	for i, c := range commands {
		if i > 0 {
			alt += "|"
		}
		alt += regexp.QuoteMeta(strings.ToLower(strings.TrimSpace(c)))
	}
	return &Classifier{
		commands: commands,
		segmentAny: regexp.MustCompile(
			`(?im)(?:^|[|;&` + "`" + `]\s*)(?:` + alt + `)\b`),
	}
}

// Risk ratings for a shell command.
const (
	RiskLow    = "low"    // runs without asking (in ask mode)
	RiskMedium = "medium" // package/system changes — ask first
	RiskHigh   = "high"   // destruction, privilege escalation — always ask
)

// ClassifyShell rates a shell command. Anything medium or high needs
// approval in "ask" mode.
func (c *Classifier) ClassifyShell(command string) string {
	if c.segmentAny.MatchString(command) {
		return RiskMedium
	}
	if pipeToShell.MatchString(command) {
		return RiskHigh
	}
	return RiskLow
}

// NeedsApproval reports whether the command must be approved in ask mode.
func (c *Classifier) NeedsApproval(command string) bool {
	return c.ClassifyShell(command) != RiskLow
}

// pythonRiskPatterns flags Python code that reaches outside its own
// process: subprocess, shell-outs, filesystem deletion/permission changes.
// This is what closes v2's run_python bypass.
var pythonRisk = []*regexp.Regexp{
	regexp.MustCompile(`(?m)\bsubprocess\b`),
	regexp.MustCompile(`(?m)\bos\.system\b`),
	regexp.MustCompile(`(?m)\bos\.popen\b`),
	regexp.MustCompile(`(?m)\bos\.remove\b|\bos\.unlink\b`),
	regexp.MustCompile(`(?m)\bshutil\.rmtree\b|\bos\.rmdir\b`),
	regexp.MustCompile(`(?m)\bos\.chmod\b|\bos\.chown\b`),
	regexp.MustCompile(`(?m)\bos\.setuid\b|\bos\.setgid\b`),
	regexp.MustCompile(`(?im)\bsudo\b`),
	regexp.MustCompile(`(?m)\brm\s+-rf\b`),
	regexp.MustCompile(`(?m)\bctypes\b`),
	regexp.MustCompile(`(?m)\beval\s*\(|\bexec\s*\(`),
}

// ClassifyPython rates a Python snippet. Flagged constructs ask for
// approval; plain arithmetic, string work, reading files, plotting etc. run
// without asking.
func (c *Classifier) ClassifyPython(code string) string {
	for _, re := range pythonRisk {
		if re.MatchString(code) {
			return RiskMedium
		}
	}
	return RiskLow
}

// ClassifyFileWrite rates a file write. Writes inside the workspace are
// routine; anything outside it touches the owner's real data.
func (c *Classifier) ClassifyFileWrite(path, workspace string) string {
	abs := path
	if !filepathIsAbs(path) {
		return RiskLow // relative → inside workspace by definition
	}
	if strings.HasPrefix(filepathClean(abs), filepathClean(workspace)+string(os.PathSeparator)) ||
		filepathClean(abs) == filepathClean(workspace) {
		return RiskLow
	}
	return RiskMedium
}

func filepathIsAbs(p string) bool {
	return strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':')
}

func filepathClean(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return strings.TrimSuffix(p, "/")
}
