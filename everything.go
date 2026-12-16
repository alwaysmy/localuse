package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// everythingClient queries the local Everything HTTP server for whole-machine
// filename lookups. Everything indexes the NTFS MFT, so this answers "where is
// this file" in milliseconds across every fixed drive, which a directory walk
// cannot.
type everythingClient struct {
	baseURL string
	http    *http.Client
}

func newEverythingClient(baseURL string) *everythingClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil
	}
	return &everythingClient{
		baseURL: baseURL,
		http: &http.Client{
			// Everything answers from an in-memory index; a slow reply means the
			// service is wedged, and this runs inline in a tool call.
			Timeout: 5 * time.Second,
		},
	}
}

type everythingHit struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Type         string `json:"type"`
	SizeBytes    int64  `json:"-"`
	SizeRaw      string `json:"size"`
	ModifiedRaw  string `json:"date_modified"`
	ModifiedTime string `json:"-"`
}

type everythingResponse struct {
	TotalResults int             `json:"totalResults"`
	Results      []everythingHit `json:"results"`
}

// search runs one query. limit is clamped by the caller; Everything itself caps
// very large counts.
func (c *everythingClient) search(ctx context.Context, query string, limit int) (everythingResponse, error) {
	var out everythingResponse

	q := url.Values{}
	q.Set("search", query)
	q.Set("json", "1")
	q.Set("path_column", "1")
	q.Set("size_column", "1")
	q.Set("date_modified_column", "1")
	q.Set("count", strconv.Itoa(limit))
	q.Set("sort", "date_modified")
	q.Set("ascending", "0")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/?"+q.Encode(), nil)
	if err != nil {
		return out, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("Everything is not reachable at %s (%w); start Everything or pass -everything-url", c.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return out, fmt.Errorf("Everything returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("Everything returned an unexpected payload: %w", err)
	}
	for i := range out.Results {
		out.Results[i].SizeBytes, _ = strconv.ParseInt(out.Results[i].SizeRaw, 10, 64)
		out.Results[i].ModifiedTime = filetimeToLocal(out.Results[i].ModifiedRaw)
	}
	return out, nil
}

// filetimeToLocal converts a Windows FILETIME (100ns ticks since 1601-01-01)
// into a readable local timestamp. Everything reports it as a decimal string.
func filetimeToLocal(raw string) string {
	ticks, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || ticks <= 0 {
		return ""
	}
	const epochDelta = 116444736000000000 // 1601-01-01 -> 1970-01-01 in 100ns ticks
	unixNano := (ticks - epochDelta) * 100
	return time.Unix(0, unixNano).Local().Format("2006-01-02 15:04:05")
}

func handleFindFiles(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	query := strings.TrimSpace(a.Query)
	if query == "" {
		return toolOutput{}, errf("invalid_args", "query is required")
	}
	ev := s.currentEverything()
	if ev == nil {
		return toolOutput{}, errf("everything_disabled", "Everything search is not configured; set Everything URL in /ui or start with -everything-url http://127.0.0.1:23333")
	}
	if a.MaxResults <= 0 {
		a.MaxResults = 50
	}
	if a.MaxResults > 100 {
		a.MaxResults = 100
	}

	// Everything queries are cheap but a stray huge one is not; bound it.
	searchCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	res, err := ev.search(searchCtx, query, a.MaxResults)
	if err != nil {
		return toolOutput{}, errf("everything_failed", "%v", err)
	}
	if len(res.Results) == 0 {
		return toolOutput{Text: fmt.Sprintf("(no matches for %q)", query)}, nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "query: %s\nmatches: %d of %d\n\n", query, len(res.Results), res.TotalResults)
	for _, h := range res.Results {
		full := h.Name
		if h.Path != "" {
			full = filepath.Join(h.Path, h.Name)
		}
		kind := "file"
		if strings.EqualFold(h.Type, "folder") || strings.EqualFold(h.Type, "dir") {
			kind = "dir "
		}
		size := ""
		if h.SizeBytes > 0 {
			size = fmt.Sprintf("  %dB", h.SizeBytes)
		}
		when := ""
		if h.ModifiedTime != "" {
			when = "  " + h.ModifiedTime
		}
		fmt.Fprintf(&b, "%s  %s%s%s\n", kind, full, size, when)
	}
	if res.TotalResults > len(res.Results) {
		fmt.Fprintf(&b, "\n... showing the %d most recently modified; refine the query or raise max_results\n", len(res.Results))
	}
	b.WriteString("\nNote: these paths may be outside the workspace roots. read only opens files inside a configured root; use shell or a workspace entry for the rest.")
	return toolOutput{Text: b.String()}, nil
}
