package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadImmich(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{"FRAME_INTERVAL": "30s"})
	if err != nil {
		t.Fatal(err)
	}
	if c.HasImmich() || c.Intervals.Photo != 20*time.Second || c.Immich.VideoChance != 30 || c.Immich.FFmpeg != "ffmpeg" {
		t.Errorf("defaults: %+v, photo stays %v", c.Immich, c.Intervals.Photo)
	}

	c, err = load(envMap{
		"IMMICH_URL": " https://photo.example.test ", "IMMICH_KEY": "key", "IMMICH_VIDEO_CHANCE": "0",
		"IMMICH_FRAME_INTERVAL": "12s", "DIVOOM_CLOCK_ID": "1", "DIVOOM_CLOCK_ID_B": "2", "DIVOOM_CLOCK_ID_VIDEO": "3",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasImmich() || c.Immich.Server != "https://photo.example.test" || c.Immich.VideoChance != 0 ||
		c.Intervals.Photo != 12*time.Second || c.Device.ClockIDVideo != 3 {
		t.Errorf("immich = %+v, photo stays %v, video dial %d", c.Immich, c.Intervals.Photo, c.Device.ClockIDVideo)
	}
}

func TestLoadImmichErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  envMap
		want string
	}{
		{"key alone", envMap{"IMMICH_KEY": "secret-key"}, "must be set together"},
		{"server alone", envMap{"IMMICH_URL": "https://photo.example.test"}, "must be set together"},
		{"plain http", envMap{"IMMICH_URL": "http://photo.example.test", "IMMICH_KEY": "secret-key"}, "invalid IMMICH_URL"},
		{"chance", envMap{"IMMICH_VIDEO_CHANCE": "101"}, "IMMICH_VIDEO_CHANCE out of range"},
		{"interval", envMap{"IMMICH_FRAME_INTERVAL": "0s"}, "IMMICH_FRAME_INTERVAL must be > 0"},
		{"negative dial", envMap{"DIVOOM_CLOCK_ID_VIDEO": "-1"}, "DIVOOM_CLOCK_ID_VIDEO must be >= 0"},
		{"shared dial", envMap{"DIVOOM_CLOCK_ID": "5", "DIVOOM_CLOCK_ID_VIDEO": "5"}, "DIVOOM_CLOCK_ID_VIDEO must differ"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := load(tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "secret-key") || strings.Contains(err.Error(), "example.test") {
				t.Errorf("error leaks the server or key: %v", err)
			}
		})
	}
}
