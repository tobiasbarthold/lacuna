package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// OpenCode runs the opencode CLI as a child process:
//
//	opencode run --archived --format json --agent plan -m <model> <prompt>
//
// in a fresh empty working directory. opencode's free models only answer requests made with
// its stock agents, so the read-only "plan" agent is used, and Lacuna refuses tool use on top:
// the first tool event in the JSON stream kills the process (ErrToolUse). Prompts often carry
// untrusted text (paper abstracts), so this matters.
type OpenCode struct {
	Bin     string // default "opencode"
	Model   string // e.g. opencode/deepseek-v4.1-flash-free
	Agent   string // default "plan"
	Timeout time.Duration
	// Args are extra arguments placed before the prompt (e.g. --standalone).
	Args []string
}

// ErrToolUse means the model tried to call a tool; the run was aborted.
var ErrToolUse = errors.New("opencode: the model tried to use a tool; run aborted")

// Name implements Backend.
func (o *OpenCode) Name() string { return KindOpenCode + ":" + o.Model }

type ocEvent struct {
	Type string `json:"type"`
	Part struct {
		Type string `json:"type"`
		Text string `json:"text"`
		Tool string `json:"tool"`
	} `json:"part"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// Complete implements Backend.
func (o *OpenCode) Complete(ctx context.Context, r Request) (string, error) {
	bin := o.Bin
	if bin == "" {
		bin = "opencode"
	}
	agent := o.Agent
	if agent == "" {
		agent = "plan"
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "lacuna-opencode-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)

	prompt := "Answer directly from the text below. Do not use any tools, do not read or write files and do not run commands.\n\n"
	if r.System != "" {
		prompt += r.System + "\n\n"
	}
	prompt += r.Prompt
	if r.JSON {
		prompt += "\n\nAnswer with JSON only."
	}
	args := []string{"run", "--archived", "--format", "json", "--agent", agent}
	if o.Model != "" {
		args = append(args, "-m", o.Model)
	}
	args = append(args, o.Args...)
	args = append(args, prompt)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 3 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &limitWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("opencode: %w", err)
	}
	var texts []string
	var runErr error
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev ocEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "tool_use" || ev.Type == "tool" || ev.Part.Type == "tool":
			runErr = ErrToolUse
		case ev.Type == "error" && ev.Error != nil:
			runErr = fmt.Errorf("opencode: %s: %s", ev.Error.Type, truncate(ev.Error.Message, 200))
		case ev.Type == "text" && ev.Part.Text != "":
			texts = append(texts, ev.Part.Text)
		}
		if runErr != nil {
			_ = cmd.Process.Kill()
			break
		}
	}
	waitErr := cmd.Wait()
	if runErr != nil {
		return "", runErr
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("opencode: %w", ctx.Err())
	}
	if waitErr != nil && len(texts) == 0 {
		return "", fmt.Errorf("opencode: %v: %s", waitErr, truncate(strings.TrimSpace(stderr.String()), 300))
	}
	if len(texts) == 0 {
		return "", fmt.Errorf("opencode: empty answer: %s", truncate(strings.TrimSpace(stderr.String()), 300))
	}
	return CleanResponse(strings.Join(texts, "\n")), nil
}

type limitWriter struct {
	w *strings.Builder
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if rest := l.n - l.w.Len(); rest > 0 {
		if len(p) > rest {
			l.w.Write(p[:rest])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}
