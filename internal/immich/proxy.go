package immich

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// serveVideo offers the video of one asset to ffmpeg under a loopback URL with
// a random path, until stop is called. ffmpeg can so read just the parts it
// needs (videos reach 200 MB, a clip takes a few), and the API key stays out of
// its command line, which every user of the host can read.
func (c *Client) serveVideo(id string) (src string, stop func(), err error) {
	target, err := url.Parse(c.api + "/assets/" + url.PathEscape(id) + "/video/playback")
	if err != nil {
		return "", nil, errors.New("build immich video url")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("listen for ffmpeg: %w", err)
	}

	quiet := log.New(io.Discard, "", 0) // ffmpeg reports a failed read itself
	path := "/" + rand.Text()
	mux := http.NewServeMux()
	mux.Handle("GET "+path, &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			byteRange := r.In.Header.Get("Range")
			r.Out.URL, r.Out.Host = target, target.Host
			r.Out.Header = http.Header{"X-Api-Key": {c.key}}
			if byteRange != "" {
				r.Out.Header.Set("Range", byteRange)
			}
		},
		// Only the video itself may pass: a redirect would send ffmpeg elsewhere.
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
				return fmt.Errorf("http %d", resp.StatusCode)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
		ErrorLog:     quiet,
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ErrorLog: quiet}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln) // always ends with ErrServerClosed from stop
	}()
	return "http://" + ln.Addr().String() + path, func() {
		_ = srv.Close() // ffmpeg is gone; nothing is left to flush
		<-done
	}, nil
}
