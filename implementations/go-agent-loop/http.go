package agentloop

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

// HTTPTransport POSTs JSON to BaseURL + path and hands back the response with its body unread. It signs the request
// (a bearer key, extra headers) and nothing else.
type HTTPTransport struct {
	// BaseURL, for example https://api.openai.com/v1 or a Super Router's /v1.
	BaseURL string
	APIKey  string
	Headers map[string]string
	Client  *http.Client
	// Idle is how long a stream may be silent. Default two minutes.
	Idle time.Duration
}

type idleBody struct {
	io.ReadCloser
	timer *time.Timer
	idle  time.Duration
	stop  context.CancelFunc
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.idle)
	return b.ReadCloser.Read(p)
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.stop()
	return err
}

// PostJSON implements Transport. A non-2xx answer is a response like any other.
func (t *HTTPTransport) PostJSON(ctx context.Context, path string, body any) (*HTTPResponse, error) {
	idle := t.Idle
	if idle == 0 {
		idle = 2 * time.Minute
	}
	ctx, stop := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+path, strings.NewReader(Stringify(body)))
	if err != nil {
		stop()
		return nil, &TransportError{Kind: "network", Message: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	client := t.Client
	if client == nil {
		client = http.DefaultClient
	}
	timer := time.AfterFunc(idle, stop)
	res, err := client.Do(req)
	if err != nil {
		kind := "network"
		if !timer.Stop() || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			kind = "timeout"
		}
		stop()
		return nil, &TransportError{Kind: kind, Message: err.Error()}
	}
	return &HTTPResponse{Status: res.StatusCode, StatusText: http.StatusText(res.StatusCode), Body: &idleBody{ReadCloser: res.Body, timer: timer, idle: idle, stop: stop}}, nil
}
