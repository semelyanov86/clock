// Package antigravityusage reads the Gemini rate-limit windows reported by the
// Google Antigravity CLI. Each fetch runs `agy --prompt /usage` in JSON print
// mode: the slash command answers from the account quota service without
// starting a model turn, so polling it costs no tokens.
package antigravityusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

const (
	defaultBinary          = "agy"
	maxStdoutBytes         = 1 << 20
	maxStderrBytes         = 16 << 10
	waitDelay              = 2 * time.Second
	fiveHourWindowDuration = 5 * time.Hour
	weeklyWindowDuration   = 7 * 24 * time.Hour
	statusSuccess          = "SUCCESS"
	geminiPrefix           = "gemini"
	window5h               = "5h"
	windowWeekly           = "weekly"
)

// errOutputTooLarge reports CLI output beyond maxStdoutBytes, which would
// otherwise be parsed as truncated JSON.
var errOutputTooLarge = errors.New("agy output exceeds size limit")

// Client reads Gemini rate limits by invoking a local Antigravity CLI.
type Client struct {
	binary string
}

// New creates an Antigravity usage client. An empty binary uses "agy" from PATH.
func New(binary string) *Client {
	if strings.TrimSpace(binary) == "" {
		binary = defaultBinary
	}
	return &Client{binary: binary}
}

// Fetch runs the CLI's /usage command and returns the Gemini group's 5-hour
// window as Primary and its weekly window as Secondary. CommandContext kills
// the process on cancellation; WaitDelay bounds the wait for any helper process
// that inherited the output pipes.
func (c *Client) Fetch(ctx context.Context) (model.ProviderUsage, error) {
	cmd := exec.CommandContext(ctx, c.binary, "--prompt", "/usage", "--output-format", "json")
	stdout := &cappedBuffer{limit: maxStdoutBytes}
	stderr := &cappedBuffer{limit: maxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay

	runErr := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return model.ProviderUsage{}, fmt.Errorf("query agy usage: %w", ctxErr)
	}
	if runErr != nil {
		return model.ProviderUsage{}, withStderr("run agy /usage", runErr, stderr.String())
	}
	if stdout.overflow {
		return model.ProviderUsage{}, errOutputTooLarge
	}
	return parse(stdout.Bytes(), time.Now())
}

type printResult struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  *struct {
		Data *struct {
			Groups []group `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type group struct {
	Name    string   `json:"name"`
	Buckets []bucket `json:"buckets"`
}

type bucket struct {
	ID                string   `json:"id"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

// parse decodes the print-mode JSON envelope and maps the Gemini buckets onto
// usage windows. The CLI reports the remaining share; the dashboard shows the
// consumed share, matching the Claude and Codex gauges.
func parse(raw []byte, now time.Time) (model.ProviderUsage, error) {
	var res printResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("decode agy output: %w", err)
	}
	if res.Status != statusSuccess {
		return model.ProviderUsage{}, fmt.Errorf("agy /usage status %q: %s", res.Status, summarize(res.Response))
	}
	if res.Command == nil || res.Command.Data == nil {
		return model.ProviderUsage{}, errors.New("agy /usage output has no command data")
	}

	var usage model.ProviderUsage
	for _, g := range res.Command.Data.Groups {
		for _, b := range g.Buckets {
			if !isGemini(g, b) {
				continue
			}
			var err error
			switch b.Window {
			case window5h:
				usage.Primary, err = toUsageWindow(b, fiveHourWindowDuration)
			case windowWeekly:
				usage.Secondary, err = toUsageWindow(b, weeklyWindowDuration)
			}
			if err != nil {
				return model.ProviderUsage{}, fmt.Errorf("decode gemini bucket %q: %w", b.ID, err)
			}
		}
	}
	if !usage.Available() {
		return model.ProviderUsage{}, errors.New("agy /usage has no gemini windows")
	}
	usage.Updated = now
	return usage, nil
}

// isGemini identifies the Gemini quota group by its bucket ids ("gemini-5h",
// "gemini-weekly"), falling back to the group's display name.
func isGemini(g group, b bucket) bool {
	if strings.HasPrefix(strings.ToLower(b.ID), geminiPrefix) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(g.Name), geminiPrefix)
}

func toUsageWindow(b bucket, duration time.Duration) (model.UsageWindow, error) {
	if b.RemainingFraction == nil {
		return model.UsageWindow{}, errors.New("remaining_fraction is missing")
	}
	remaining := *b.RemainingFraction
	if remaining < 0 || remaining > 1 {
		return model.UsageWindow{}, fmt.Errorf("remaining_fraction out of range: %v", remaining)
	}

	var resetAt time.Time
	if b.ResetTime != "" {
		t, err := time.Parse(time.RFC3339, b.ResetTime)
		if err != nil {
			return model.UsageWindow{}, fmt.Errorf("parse reset_time: %w", err)
		}
		resetAt = t
	}
	return model.UsageWindow{
		Utilization: 1 - remaining,
		Duration:    duration,
		ResetAt:     resetAt,
		Valid:       true,
	}, nil
}

// summarize trims a CLI message to one bounded line for error context.
func summarize(s string) string {
	const maxLen = 200
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) > maxLen {
		return string(runes[:maxLen]) + "…"
	}
	return string(runes)
}

func withStderr(action string, err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return fmt.Errorf("%s: %w", action, err)
	}
	return fmt.Errorf("%s: %w; stderr: %s", action, err, stderr)
}

// cappedBuffer keeps at most limit bytes and records whether more arrived. It
// always reports a full write so the process is never blocked or failed by a
// noisy stream.
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if len(p) > remaining {
		b.overflow = true
	}
	if remaining > 0 {
		// bytes.Buffer.Write never returns an error; it panics on OOM instead.
		_, _ = b.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *cappedBuffer) String() string { return b.buf.String() }
