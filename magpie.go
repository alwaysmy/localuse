package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const defaultMagpieURL = "http://127.0.0.1:3425"
const magpieCacheTTL = 30 * time.Second

type magpieModel struct {
	ID              string   `json:"id"`
	DisplayName     string   `json:"display_name,omitempty"`
	Label           string   `json:"label,omitempty"`
	OwnedBy         string   `json:"owned_by,omitempty"`
	ContextLength   int      `json:"context_length,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	Reasoning       bool     `json:"reasoning,omitempty"`
	ReasoningLevels []string `json:"reasoning_levels,omitempty"`
	RoutingGroup    bool     `json:"routing_group,omitempty"`
}

type magpieCatalog struct {
	URL       string        `json:"url"`
	Connected bool          `json:"connected"`
	Total     int           `json:"total"`
	Error     string        `json:"error,omitempty"`
	Models    []magpieModel `json:"models"`
}

type magpieClient struct {
	baseURL string
	http    *http.Client

	mu       sync.Mutex
	cached   *magpieCatalog
	cachedAt time.Time
}

func newMagpieClient(baseURL string) *magpieClient {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		return nil
	}
	return &magpieClient{
		baseURL: u,
		http:    &http.Client{Timeout: 3 * time.Second},
	}
}

func (c *magpieClient) Models(ctx context.Context, forceRefresh bool) magpieCatalog {
	if c == nil {
		return magpieCatalog{Connected: false, Error: "magpie integration disabled"}
	}
	c.mu.Lock()
	if !forceRefresh && c.cached != nil && time.Since(c.cachedAt) < magpieCacheTTL {
		cp := *c.cached
		c.mu.Unlock()
		return cp
	}
	c.mu.Unlock()

	cat := c.fetch(ctx)

	c.mu.Lock()
	c.cached = &cat
	c.cachedAt = time.Now()
	c.mu.Unlock()
	return cat
}

func (c *magpieClient) fetch(ctx context.Context) magpieCatalog {
	cat := magpieCatalog{URL: c.baseURL}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/models", nil)
	if err != nil {
		cat.Error = err.Error()
		return cat
	}
	resp, err := c.http.Do(req)
	if err != nil {
		cat.Error = err.Error()
		return cat
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cat.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return cat
	}
	var raw struct {
		Data []struct {
			ID              string   `json:"id"`
			DisplayName     string   `json:"display_name"`
			MagpieLabel     string   `json:"magpie_label"`
			OwnedBy         string   `json:"owned_by"`
			ContextLength   int      `json:"context_length"`
			ContextWindow   int      `json:"context_window"`
			MaxOutputTokens int      `json:"max_output_tokens"`
			Reasoning       bool     `json:"reasoning"`
			ReasoningLevels []string `json:"reasoning_levels"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		cat.Error = "invalid JSON: " + err.Error()
		return cat
	}
	models := make([]magpieModel, 0, len(raw.Data))
	for _, m := range raw.Data {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		ctxLen := m.ContextLength
		if ctxLen == 0 {
			ctxLen = m.ContextWindow
		}
		isGroup := strings.Contains(strings.ToLower(m.MagpieLabel), "routing group") ||
			strings.HasPrefix(m.ID, "auto/") ||
			strings.HasPrefix(m.ID, "office/group/") ||
			strings.HasPrefix(m.ID, "office/auto/")
		models = append(models, magpieModel{
			ID:              m.ID,
			DisplayName:     m.DisplayName,
			Label:           m.MagpieLabel,
			OwnedBy:         m.OwnedBy,
			ContextLength:   ctxLen,
			MaxOutputTokens: m.MaxOutputTokens,
			Reasoning:       m.Reasoning,
			ReasoningLevels: m.ReasoningLevels,
			RoutingGroup:    isGroup,
		})
	}
	// Put routing groups first, then sort alphabetically by ID.
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].RoutingGroup != models[j].RoutingGroup {
			return models[i].RoutingGroup
		}
		return models[i].ID < models[j].ID
	})
	cat.Connected = true
	cat.Total = len(models)
	cat.Models = models
	return cat
}

func filterMagpieModels(models []magpieModel, query string, limit int) []magpieModel {
	q := strings.ToLower(strings.TrimSpace(query))
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}
	out := make([]magpieModel, 0, min(limit, len(models)))
	for _, m := range models {
		if q != "" {
			hay := strings.ToLower(m.ID + " " + m.DisplayName + " " + m.Label + " " + m.OwnedBy)
			if !strings.Contains(hay, q) {
				continue
			}
		} else if !m.RoutingGroup && len(out) >= 15 {
			// Without a query, prefer routing groups so the list stays concise;
			// still fill up to 15 if fewer routing groups exist.
			continue
		}
		out = append(out, m)
		if len(out) >= limit {
			break
		}
	}
	return out
}
