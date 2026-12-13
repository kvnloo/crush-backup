package discover

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"charm.land/catwalk/v3/pkg/catwalk"
)

func init() {
	RegisterEnricher("ollama", &ollamaEnricher{})
}

// ollamaShowResponse mirrors the response from Ollama's POST /api/show
// endpoint. Only the fields we care about are decoded.
type ollamaShowResponse struct {
	ModelInfo    map[string]any `json:"model_info"`
	Capabilities []string       `json:"capabilities"`
	// ServingContextLength is the window Ollama will actually run when it
	// is fixed by OLLAMA_CONTEXT_LENGTH or a Modelfile; empty when Ollama
	// picks one from VRAM at load time.
	ServingContextLength int64 `json:"serving_context_length"`
}

// ollamaPsResponse mirrors GET /api/ps, which reports the window each
// loaded model is running with.
type ollamaPsResponse struct {
	Models []struct {
		Name          string `json:"name"`
		Model         string `json:"model"`
		ContextLength int64  `json:"context_length"`
	} `json:"models"`
}

// ollamaEnricher fetches model metadata from Ollama's /api/show
// endpoint and populates context window on discovered models. A model
// Ollama says cannot call tools is left out, since Crush sends tools on
// every request and Ollama refuses them for such a model.
type ollamaEnricher struct{}

func (e *ollamaEnricher) EnrichModels(ctx context.Context, cfg Config, resolver Resolver, models []catwalk.Model) ([]catwalk.Model, error) {
	// Collect indices that need enrichment.
	var needEnrichment []int
	for i := range models {
		if models[i].ContextWindow == 0 {
			needEnrichment = append(needEnrichment, i)
		}
	}
	if len(needEnrichment) == 0 {
		return models, nil
	}

	// Fetch metadata concurrently with bounded parallelism.
	type result struct {
		index         int
		contextLength int64
		noTools       bool
	}

	results := make([]result, len(needEnrichment))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 5) // Max 5 concurrent requests.

	for ri, idx := range needEnrichment {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			resp, err := doRequest(ctx, http.MethodPost, stripV1Suffix(cfg.BaseURL), "/api/show",
				cfg.APIKey, cfg.ExtraHeaders, resolver,
				map[string]string{"model": models[idx].ID})
			if err != nil {
				return
			}
			defer resp.Body.Close()

			var showResp ollamaShowResponse
			if err := json.NewDecoder(resp.Body).Decode(&showResp); err != nil {
				return
			}

			contextLength := showResp.ServingContextLength
			if contextLength <= 0 {
				// The trained maximum, which Ollama may run well below.
				contextLength = extractContextLength(showResp.ModelInfo)
			}
			results[ri] = result{
				index:         idx,
				contextLength: contextLength,
				noTools:       lacksTools(showResp.Capabilities),
			}
		})
	}
	wg.Wait()

	// A loaded model's running window beats anything else: Ollama's own
	// default can be far below the trained maximum on smaller machines.
	running := loadedContextLengths(ctx, cfg, resolver)

	var dropped []int
	for _, r := range results {
		if r.noTools {
			slog.Warn("Leaving out an Ollama model that cannot call tools",
				"provider", cfg.ID, "model", models[r.index].ID,
				"hint", "its template has no tools; Ollama's /api/show lists its capabilities")
			dropped = append(dropped, r.index)
			continue
		}
		if n := running[ollamaModelKey(models[r.index].ID)]; n > 0 {
			models[r.index].ContextWindow = n
		} else if r.contextLength > 0 {
			models[r.index].ContextWindow = r.contextLength
		}
	}
	if len(dropped) == 0 {
		return models, nil
	}
	kept := make([]catwalk.Model, 0, len(models)-len(dropped))
	for i, m := range models {
		if !slices.Contains(dropped, i) {
			kept = append(kept, m)
		}
	}
	return kept, nil
}

// loadedContextLengths returns the running context window of each model
// Ollama has loaded, keyed by ollamaModelKey. Failures return nothing.
func loadedContextLengths(ctx context.Context, cfg Config, resolver Resolver) map[string]int64 {
	resp, err := doRequest(ctx, http.MethodGet, stripV1Suffix(cfg.BaseURL), "/api/ps",
		cfg.APIKey, cfg.ExtraHeaders, resolver, nil)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var ps ollamaPsResponse
	if json.NewDecoder(resp.Body).Decode(&ps) != nil {
		return nil
	}
	out := make(map[string]int64, len(ps.Models))
	for _, m := range ps.Models {
		if m.ContextLength > 0 {
			out[ollamaModelKey(cmp.Or(m.Model, m.Name))] = m.ContextLength
		}
	}
	return out
}

// ollamaModelKey names a model the same whether or not ":latest" is
// spelled out, as Ollama treats both as one.
func ollamaModelKey(id string) string {
	return strings.TrimSuffix(id, ":latest")
}

// lacksTools reports whether Ollama's capabilities for a model say it
// cannot call tools. An Ollama too old to report capabilities says
// nothing, and the model is kept.
func lacksTools(capabilities []string) bool {
	return len(capabilities) > 0 && !slices.Contains(capabilities, "tools")
}

// extractContextLength finds the context_length value in Ollama's
// model_info map. The key is architecture-specific (e.g.
// "llama.context_length", "qwen2.context_length"), so we scan for any
// key ending in ".context_length".
func extractContextLength(info map[string]any) int64 {
	for k, v := range info {
		if !strings.HasSuffix(k, ".context_length") {
			continue
		}
		switch n := v.(type) {
		case float64:
			return int64(n)
		case int64:
			return n
		case json.Number:
			i, err := n.Int64()
			if err == nil {
				return i
			}
		}
	}
	return 0
}
