package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadFirefly(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{})
	if err != nil {
		t.Fatal(err)
	}
	if c.HasFirefly() {
		t.Error("the finances page should be opt-in")
	}

	c, err = load(envMap{"FIREFLY_SERVER": " https://finance.example.test ", "FIREFLY_TOKEN": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasFirefly() || c.Firefly.Server != "https://finance.example.test" || c.Intervals.Finances != 10*time.Minute {
		t.Errorf("firefly = %+v every %v", c.Firefly, c.Intervals.Finances)
	}
	if want := []string{"Инвестиционный счёт", "Paypal"}; !slices.Equal(c.Firefly.ExcludeAccounts, want) {
		t.Errorf("default exclusions = %q", c.Firefly.ExcludeAccounts)
	}

	for raw, want := range map[string][]string{"": {}, "A, B b ,": {"A", "B b"}} {
		c, err = load(envMap{"FIREFLY_EXCLUDE_ACCOUNTS": raw})
		if err != nil || !slices.Equal(c.Firefly.ExcludeAccounts, want) {
			t.Errorf("exclusions %q = %q, %v", raw, c.Firefly.ExcludeAccounts, err)
		}
	}
}

func TestLoadFireflyErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  envMap
		want string
	}{
		{"token alone", envMap{"FIREFLY_TOKEN": "secret-token"}, "must be set together"},
		{"server alone", envMap{"FIREFLY_SERVER": "https://finance.example.test"}, "must be set together"},
		{"plain http", envMap{"FIREFLY_SERVER": "http://finance.example.test", "FIREFLY_TOKEN": "secret-token"}, "invalid FIREFLY_SERVER"},
		{"zero interval", envMap{"FIREFLY_INTERVAL": "0s"}, "FIREFLY_INTERVAL must be > 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := load(tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "example.test") {
				t.Errorf("error leaks the server or token: %v", err)
			}
		})
	}
}
