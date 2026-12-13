package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Record transitions, not every poll. Re-read CI even on a previously failed
// SHA so a legitimate rerun can unblock it. A new head is a new attempt.
type notice struct {
	Repository string    `json:"repository"`
	Number     int       `json:"pr"`
	Head       string    `json:"head"`
	Status     string    `json:"status"`
	DryRun     bool      `json:"dryRun"`
	At         time.Time `json:"at"`
}

func (r *runner) notice(ctx context.Context, repo string, number int, head, status string) {
	if r.LastStatus == nil {
		r.LastStatus = map[string]notice{}
	}
	for key, prev := range r.LastStatus {
		if r.now.Sub(prev.At) > 30*24*time.Hour {
			delete(r.LastStatus, key)
		}
	}
	key := fmt.Sprintf("%s#%d", repo, number)
	n := notice{repo, number, head, status, !r.EnableMerges, r.now}
	if prev, ok := r.LastStatus[key]; ok && prev.Head == head && prev.Status == status && prev.DryRun == n.DryRun {
		return
	}
	r.LastStatus[key] = n
	data, _ := json.Marshal(n)
	fmt.Println(string(data))
	// Notifications are optional and best effort. Never interrupt a journaled
	// promotion, forward GitHub credentials or log a private webhook URL.
	if r.notifyURL != "" && status != "pending" && status != "observing" && !sendNotice(ctx, r.notifyURL, data) {
		fmt.Println(`{"warning":"notification delivery failed"}`)
	}
}

func sendNotice(ctx context.Context, endpoint string, data []byte) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(data))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode >= 200 && res.StatusCode < 300
}
