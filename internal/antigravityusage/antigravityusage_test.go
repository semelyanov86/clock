package antigravityusage

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// liveSample is a trimmed copy of real `agy --prompt /usage --output-format
// json` output (Antigravity CLI 1.5.13).
const liveSample = `{"conversation_id":"","status":"SUCCESS",` +
	`"response":"Gemini Models\tWeekly Limit Remaining\t69%\t2026-11-25T07:01:29Z\n",` +
	`"duration_seconds":0,"num_turns":0,"usage":{"total_tokens":0},` +
	`"command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly",` +
	`"remaining_fraction":0.6891297698020935,"reset_time":"2026-11-25T07:01:29Z"},` +
	`{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h",` +
	`"remaining_fraction":0.9968307018280029,"reset_time":"2026-11-21T12:27:51Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":0.1,"reset_time":"2026-11-28T07:37:47Z"},` +
	`{"id":"3p-5h","window":"5h","remaining_fraction":0.2,"reset_time":"2026-11-21T12:37:47Z"}]}]}}}`

func TestParseLiveSample(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	got, err := parse([]byte(liveSample), now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !got.Updated.Equal(now) {
		t.Errorf("Updated = %v, want %v", got.Updated, now)
	}

	tests := []struct {
		name     string
		gotUtil  float64
		wantUtil float64
		gotDur   time.Duration
		wantDur  time.Duration
		gotReset time.Time
		want     string
	}{
		{
			name:    "5h window is primary",
			gotUtil: got.Primary.Utilization, wantUtil: 1 - 0.9968307018280029,
			gotDur: got.Primary.Duration, wantDur: 5 * time.Hour,
			gotReset: got.Primary.ResetAt, want: "2026-11-21T12:27:51Z",
		},
		{
			name:    "weekly window is secondary",
			gotUtil: got.Secondary.Utilization, wantUtil: 1 - 0.6891297698020935,
			gotDur: got.Secondary.Duration, wantDur: 7 * 24 * time.Hour,
			gotReset: got.Secondary.ResetAt, want: "2026-11-25T07:01:29Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if math.Abs(tt.gotUtil-tt.wantUtil) > 1e-9 {
				t.Errorf("Utilization = %v, want %v (the Claude/GPT group must be ignored)", tt.gotUtil, tt.wantUtil)
			}
			if tt.gotDur != tt.wantDur {
				t.Errorf("Duration = %v, want %v", tt.gotDur, tt.wantDur)
			}
			if want, _ := time.Parse(time.RFC3339, tt.want); !tt.gotReset.Equal(want) {
				t.Errorf("ResetAt = %v, want %v", tt.gotReset, want)
			}
		})
	}
	if !got.Primary.Valid || !got.Secondary.Valid {
		t.Errorf("valid flags = primary:%v secondary:%v", got.Primary.Valid, got.Secondary.Valid)
	}
}

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		raw           string
		wantErr       string
		wantPrimary   bool
		wantSecondary bool
	}{
		{
			name: "weekly only",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[` +
				`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.5}]}]}}}`,
			wantSecondary: true,
		},
		{
			name: "group matched by name when ids change",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[` +
				`{"id":"g-5h","window":"5h","remaining_fraction":1}]}]}}}`,
			wantPrimary: true,
		},
		{
			name:    "failed status carries the CLI message",
			raw:     `{"status":"ERROR","response":"You are not logged into Antigravity."}`,
			wantErr: "not logged into Antigravity",
		},
		{
			name:    "no command data",
			raw:     `{"status":"SUCCESS","response":"ok"}`,
			wantErr: "no command data",
		},
		{
			name: "no gemini group",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Claude and GPT models","buckets":[` +
				`{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`,
			wantErr: "no gemini windows",
		},
		{
			name: "missing remaining fraction",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[` +
				`{"id":"gemini-5h","window":"5h"}]}]}}}`,
			wantErr: "remaining_fraction is missing",
		},
		{
			name: "remaining fraction out of range",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[` +
				`{"id":"gemini-5h","window":"5h","remaining_fraction":1.5}]}]}}}`,
			wantErr: "out of range",
		},
		{
			name: "bad reset time",
			raw: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[` +
				`{"id":"gemini-5h","window":"5h","remaining_fraction":1,"reset_time":"soon"}]}]}}}`,
			wantErr: "parse reset_time",
		},
		{
			name:    "not json",
			raw:     "Gemini Models\tWeekly Limit Remaining\t69%",
			wantErr: "decode agy output",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parse([]byte(tt.raw), time.Now())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parse error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got.Primary.Valid != tt.wantPrimary || got.Secondary.Valid != tt.wantSecondary {
				t.Errorf("valid flags = primary:%v secondary:%v, want %v/%v",
					got.Primary.Valid, got.Secondary.Valid, tt.wantPrimary, tt.wantSecondary)
			}
		})
	}
}

func TestSummarizeBoundsMessage(t *testing.T) {
	t.Parallel()

	got := summarize(strings.Repeat("ы ", 300))
	if n := len([]rune(got)); n > 201 {
		t.Errorf("summary has %d runes, want at most 201", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("summary %q should be ellipsized", got)
	}
}

// Process-backed tests intentionally run serially: concurrently creating and
// executing fresh scripts can return ETXTBSY on overlay filesystems used by CI.
func TestFetchWithFakeProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}

	binary := writeFakeAgy(t, `
[ "$*" = "--prompt /usage --output-format json" ] || { echo "unexpected args: $*" >&2; exit 3; }
cat <<'EOF'
`+liveSample+`
EOF
`)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	usage, err := New(binary).Fetch(ctx)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !usage.Primary.Valid || !usage.Secondary.Valid {
		t.Errorf("usage = %+v", usage)
	}
}

func TestFetchReportsNonZeroExitAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}

	binary := writeFakeAgy(t, `
printf '%s\n' 'simulated agy failure' >&2
exit 7
`)

	_, err := New(binary).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "simulated agy failure") {
		t.Fatalf("Fetch error = %v, want stderr context", err)
	}
}

func TestFetchRejectsOversizedOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}

	binary := writeFakeAgy(t, `
i=0
while [ "$i" -lt 30000 ]; do
    printf '%s' '0123456789012345678901234567890123456789'
    i=$((i + 1))
done
`)

	_, err := New(binary).Fetch(context.Background())
	if !errors.Is(err, errOutputTooLarge) {
		t.Fatalf("Fetch error = %v, want %v", err, errOutputTooLarge)
	}
}

func TestFetchCancellationStopsProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}

	binary := writeFakeAgy(t, `
while :; do
    :
done
`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err := New(binary).Fetch(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("cancelled Fetch returned after %v", elapsed)
	}
}

func TestFetchLive(t *testing.T) {
	if os.Getenv("ANTIGRAVITY_USAGE_LIVE") != "1" {
		t.Skip("set ANTIGRAVITY_USAGE_LIVE=1 to query the installed Antigravity CLI")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	usage, err := New(os.Getenv("ANTIGRAVITY_BIN")).Fetch(ctx)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !usage.Available() {
		t.Fatalf("live usage is incomplete: %+v", usage)
	}
	t.Logf(
		"Gemini usage: 5h=%.0f%% weekly=%.0f%%",
		usage.Primary.Utilization*100,
		usage.Secondary.Utilization*100,
	)
}

func writeFakeAgy(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "agy")
	content := "#!/bin/sh\nset -eu\n" + body
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	return path
}

// TestFetchChildEnvironmentIsMinimal pins R10: the service's secrets are not
// passed to agy, its own GEMINI_/GOOGLE_ settings are.
func TestFetchChildEnvironmentIsMinimal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}
	t.Setenv("FAVQS_API_TOKEN", "marker-secret")
	t.Setenv("GEMINI_CLI_HOME", "/tmp/gemini-marker")
	binary := writeFakeAgy(t, `
if [ -n "${FAVQS_API_TOKEN:-}" ]; then echo "leaked" >&2; exit 3; fi
if [ "${GEMINI_CLI_HOME:-}" != /tmp/gemini-marker ]; then echo "GEMINI_CLI_HOME missing" >&2; exit 4; fi
cat <<'EOF'
`+liveSample+`
EOF
`)
	if _, err := New(binary).Fetch(t.Context()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
}

// TestFetchToleratesLingeringHelper: a helper process left holding the pipes
// after agy exited cleanly does not turn a complete answer into an error.
func TestFetchToleratesLingeringHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}
	binary := writeFakeAgy(t, `
sleep 30 &
cat <<'EOF'
`+liveSample+`
EOF
`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	if _, err := New(binary).Fetch(ctx); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("Fetch took %v", elapsed)
	}
}

// TestFetchKillsHelpersItLeavesBehind pins the review's D01 finding: agy's
// helpers are killed before Fetch returns, on success and on cancellation.
func TestFetchKillsHelpersItLeavesBehind(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}
	answer := "cat <<'EOF'\n" + liveSample + "\nEOF\n"
	for name, tail := range map[string]string{"success": answer, "cancelled": "sleep 30\n"} {
		t.Run(name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "helper.pid")
			binary := writeFakeAgy(t, "sleep 30 >/dev/null 2>&1 &\necho $! > '"+pidFile+"'\n"+tail)
			timeout := 20 * time.Second
			if name == "cancelled" {
				timeout = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			_, err := New(binary).Fetch(ctx)
			if (err == nil) != (name == "success") {
				t.Fatalf("Fetch err = %v", err)
			}
			waitHelperGone(t, pidFile)
		})
	}
}

// waitHelperGone reads the helper's pid and waits until it no longer runs (a
// zombie awaiting its new parent counts as gone).
func waitHelperGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("pid file: %v", err)
	}
	pid := strings.TrimSpace(string(raw))
	deadline := time.Now().Add(3 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + pid + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err == nil {
			fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
			if len(fields) > 0 && fields[0] == "Z" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper %s still running after Fetch returned", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFetchRedactsStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake executable uses /bin/sh")
	}
	binary := writeFakeAgy(t, `
echo "login required: refresh_token=ya29-secret-marker" >&2
exit 1
`)
	_, err := New(binary).Fetch(t.Context())
	if err == nil || strings.Contains(err.Error(), "ya29-secret-marker") || !strings.Contains(err.Error(), "login required") {
		t.Fatalf("err = %v, want a redacted stderr summary", err)
	}
}
