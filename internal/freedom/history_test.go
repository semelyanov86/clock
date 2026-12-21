package freedom

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

func TestParseHistory(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, moscow).UTC() }
	unix := func(d int) string { return strconv.FormatInt(day(d).Unix(), 10) }
	tests := []struct {
		name    string
		raw     string
		symbol  string
		want    []model.PricePoint
		wantErr string
	}{
		{
			name:   "closes in time order",
			raw:    `{"hloc":{"SP500.IDX":[[3,1,2,2.5],[4,2,3,3.5]]},"xSeries":{"SP500.IDX":[` + unix(18) + `,` + unix(21) + `]}}`,
			symbol: "SP500.IDX",
			want:   []model.PricePoint{{Time: day(18), Close: 2.5}, {Time: day(21), Close: 3.5}},
		},
		{
			name:   "unsorted, duplicated and string numbers",
			raw:    `{"hloc":{"BRF7":[["9","8","8","8.5"],[7,6,6,6.5],[7,6,6,6.6]]},"xSeries":{"BRF7":[` + unix(21) + `,` + unix(19) + `,"` + unix(19) + `"]}}`,
			symbol: "BRF7",
			want:   []model.PricePoint{{Time: day(19), Close: 6.5}, {Time: day(21), Close: 8.5}},
		},
		{
			name:   "case-insensitive key and unusable bars skipped",
			raw:    `{"hloc":{"dax.idx":[[1,1,1,0],[1,1,1],[2,2,2,null],[5,4,4,4.5]]},"xSeries":{"dax.idx":[` + unix(15) + `,` + unix(16) + `,` + unix(17) + `,` + unix(18) + `]}}`,
			symbol: "DAX.IDX",
			want:   []model.PricePoint{{Time: day(18), Close: 4.5}},
		},
		{name: "bars and times differ", raw: `{"hloc":{"X":[[1,1,1,1]]},"xSeries":{"X":[]}}`, symbol: "X", wantErr: "1 bars but 0 times"},
		{name: "symbol missing", raw: `{"hloc":{"Y":[[1,1,1,1]]},"xSeries":{"Y":[1]}}`, symbol: "X", wantErr: "no bars for X"},
		{name: "nothing usable", raw: `{"hloc":{"X":[[1,1,1,-1]]},"xSeries":{"X":[1]}}`, symbol: "X", wantErr: "no usable bars"},
		{name: "not json", raw: `<html>`, symbol: "X", wantErr: "decode getHloc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseHistory(json.RawMessage(tt.raw), tt.symbol)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if !got[i].Time.Equal(tt.want[i].Time) || got[i].Close != tt.want[i].Close {
					t.Errorf("point %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// TestHistoryRequest pins the getHloc request: the SDK's parameters, the date
// range in Moscow time, and a signed POST like every other command.
func TestHistoryRequest(t *testing.T) {
	t.Parallel()
	g, srv := newGateway(t, func(w http.ResponseWriter, cmd string, _ gatewayReq) {
		if cmd != cmdHistory {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"hloc":{"SP500.IDX":[[1,1,1,7335.19]]},"xSeries":{"SP500.IDX":[1797800400]}}`)
	})
	c := newTestClient(t, srv.URL)
	from := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 21, 21, 30, 0, 0, time.UTC)
	got, err := c.History(context.Background(), " SP500.IDX ", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Close != 7335.19 || got[0].Time.Unix() != 1797800400 {
		t.Fatalf("History = %+v", got)
	}
	reqs := g.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	var p historyParams
	if err := json.Unmarshal([]byte(reqs[0].Body), &p); err != nil {
		t.Fatal(err)
	}
	want := historyParams{ID: "SP500.IDX", Count: -1, Timeframe: 1440,
		DateFrom: "21.11.2026 15:00", DateTo: "22.12.2026 00:30", IntervalMode: "OpenRay"}
	if p != want {
		t.Errorf("params = %+v, want %+v", p, want)
	}
	if reqs[0].Method != http.MethodPost || !strings.HasSuffix(reqs[0].Path, "/getHloc") || reqs[0].Sig != expectedSig(reqs[0].Body, reqs[0].Timestamp) {
		t.Errorf("request = %s %s sig ok=%v", reqs[0].Method, reqs[0].Path, reqs[0].Sig == expectedSig(reqs[0].Body, reqs[0].Timestamp))
	}
}

func TestHistoryRejectsBadInput(t *testing.T) {
	t.Parallel()
	_, srv := newGateway(t, answer(`{}`))
	c := newTestClient(t, srv.URL)
	now := time.Now()
	if _, err := c.History(context.Background(), " ", now.Add(-time.Hour), now); err == nil {
		t.Error("blank symbol accepted")
	}
	if _, err := c.History(context.Background(), "X", now, now); err == nil {
		t.Error("empty range accepted")
	}
	if _, err := c.History(context.Background(), "X", now.Add(-time.Hour), now); err == nil {
		t.Error("answer without bars accepted")
	}
}
