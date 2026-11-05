package sqlite_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/embed"
	"github.com/atomicpages/wayfindr/internal/store"
)

// update regenerates the golden vectors; see TestGenerateHybridGolden.
var update = flag.Bool("update", false, "regenerate testdata/golden/vectors-<model id>.json from a live embedding provider")

// goldenVectors is a testdata/golden/vectors-<model id>.json file: real
// embeddings of every fixture tool's embed text and every golden query,
// made by one model.
type goldenVectors struct {
	ModelID string `json:"model_id"`
	// Model and Dimensions are informational; ModelID is the identity.
	Model      string                `json:"model"`
	Dimensions int                   `json:"dimensions"`
	Tools      map[string]goldenTool `json:"tools"`   // by qualified name
	Queries    map[string][]float32  `json:"queries"` // by query text
}

// goldenTool is one tool's vector, with the sha256 of the embed text it
// was made from, so a fixture edit that changes the text is caught.
type goldenTool struct {
	TextSHA256 string    `json:"text_sha256"`
	Vector     []float32 `json:"vector"`
}

func embedTextHash(tl store.Tool) string {
	sum := sha256.Sum256([]byte(catalog.EmbedText(tl)))
	return hex.EncodeToString(sum[:])
}

// TestSearchGoldenHybrid checks hybrid search quality (design §10) with
// real embeddings: every lexical expectation in queries.json still holds,
// and so does every expectation in hybrid_queries.json, which lexical
// search alone cannot meet. It runs once per vectors file and skips when
// there is none; TestGenerateHybridGolden makes one.
func TestSearchGoldenHybrid(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(goldenDir(), "vectors-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Skip("no testdata/golden/vectors-*.json: generate one with a live provider (wayfindr-mvg.4; see testdata/golden/README.md)")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) { runHybridGolden(t, f) })
	}
}

func runHybridGolden(t *testing.T, path string) {
	raw, err := os.ReadFile(path) //nolint:gosec // path comes from globbing testdata.
	if err != nil {
		t.Fatal(err)
	}
	var gv goldenVectors
	if err := json.Unmarshal(raw, &gv); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	s, user, tools := newGoldenStore(t)
	for connector, ts := range tools {
		var vecs [][]float32
		for _, tl := range ts {
			name := connector + "." + tl.Name
			gt, ok := gv.Tools[name]
			if !ok || gt.TextSHA256 != embedTextHash(tl) {
				t.Fatalf("%s has no vector for the current text of %s: regenerate it (TestGenerateHybridGolden)", path, name)
			}
			vecs = append(vecs, gt.Vector)
		}
		embedAs(t, s, user, gv.ModelID, ts, vecs...)
	}

	lexical := loadGoldenQueries(t, "queries.json")
	hybrid := loadGoldenQueries(t, "hybrid_queries.json")
	run := func(q goldenQuery, withVector bool) []string {
		sq := store.SearchQuery{UserID: user, Text: q.Query, Connectors: q.Connectors, Page: 1, Size: 5}
		if withVector {
			vec, ok := gv.Queries[q.Query]
			if !ok {
				t.Fatalf("%s has no vector for query %q: regenerate it (TestGenerateHybridGolden)", path, q.Query)
			}
			sq.Vector, sq.ModelID = vec, gv.ModelID
		}
		return q.failures(qualified(search(t, s, sq)))
	}

	for _, q := range slices.Concat(lexical, hybrid) {
		t.Run(q.Kind+"/"+q.Query, func(t *testing.T) {
			for _, f := range run(q, true) {
				t.Error(f)
			}
		})
	}

	// The hybrid expectations must be ones lexical search misses, or they
	// show no improvement.
	lexicalMet := 0
	for _, q := range hybrid {
		if len(run(q, false)) == 0 {
			lexicalMet++
		}
	}
	t.Logf("lexical-only meets %d of %d hybrid expectations", lexicalMet, len(hybrid))
	if lexicalMet == len(hybrid) {
		t.Error("lexical-only search meets every hybrid expectation; hybrid_queries.json shows no improvement")
	}
}

// TestGenerateHybridGolden writes testdata/golden/vectors-<model id>.json
// from a live embedding provider, configured by the same variables as
// internal/embed's live test:
//
//	WAYFINDR_EMBED_LIVE_URL=http://localhost:11434/v1 \
//	WAYFINDR_EMBED_LIVE_MODEL=qwen3-embedding \
//	WAYFINDR_EMBED_LIVE_DIMENSIONS=1024 \
//	go test ./internal/store/sqlite -run TestGenerateHybridGolden -args -update
//
// (plus WAYFINDR_EMBED_LIVE_KEY for a provider that needs one). Rerun it
// whenever a fixture tool or query changes.
func TestGenerateHybridGolden(t *testing.T) {
	if !*update {
		t.Skip("run with -args -update to regenerate the golden vectors")
	}
	base := os.Getenv("WAYFINDR_EMBED_LIVE_URL")
	if base == "" {
		t.Fatal("-update needs WAYFINDR_EMBED_LIVE_URL, _MODEL, _DIMENSIONS, and optionally _KEY")
	}
	dims, err := strconv.Atoi(os.Getenv("WAYFINDR_EMBED_LIVE_DIMENSIONS"))
	if err != nil {
		t.Fatalf("WAYFINDR_EMBED_LIVE_DIMENSIONS: %v", err)
	}
	cfg := embed.Config{
		BaseURL:    base,
		Model:      os.Getenv("WAYFINDR_EMBED_LIVE_MODEL"),
		Dimensions: dims,
		APIKey:     os.Getenv("WAYFINDR_EMBED_LIVE_KEY"),
	}
	c, err := embed.New(cfg, &http.Client{}, zerolog.New(zerolog.NewTestWriter(t)))
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	var names, texts, hashes []string
	tools := loadGoldenTools(t)
	for _, connector := range slices.Sorted(maps.Keys(tools)) {
		for _, tl := range tools[connector] {
			names = append(names, connector+"."+tl.Name)
			texts = append(texts, catalog.EmbedText(tl))
			hashes = append(hashes, embedTextHash(tl))
		}
	}
	var queries []string
	for _, q := range slices.Concat(loadGoldenQueries(t, "queries.json"), loadGoldenQueries(t, "hybrid_queries.json")) {
		if !slices.Contains(queries, q.Query) {
			queries = append(queries, q.Query)
		}
	}

	vecs, err := c.Embed(ctx, slices.Concat(texts, queries))
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	gv := goldenVectors{
		ModelID:    c.ModelID(),
		Model:      cfg.Model,
		Dimensions: dims,
		Tools:      map[string]goldenTool{},
		Queries:    map[string][]float32{},
	}
	for i, name := range names {
		gv.Tools[name] = goldenTool{TextSHA256: hashes[i], Vector: vecs[i]}
	}
	for i, q := range queries {
		gv.Queries[q] = vecs[len(names)+i]
	}
	out, err := marshalGoldenVectors(gv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(goldenDir(), "vectors-"+gv.ModelID+".json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s: %d tools, %d queries", path, len(names), len(queries))
}

// marshalGoldenVectors writes gv as JSON with one tool or query per line,
// in key order, so a regenerated file diffs line by line.
func marshalGoldenVectors(gv goldenVectors) ([]byte, error) {
	var b bytes.Buffer
	field := func(key string, v any, last bool) error {
		k, _ := json.Marshal(key)
		val, err := json.Marshal(v)
		if err != nil {
			return err
		}
		b.Write(k)
		b.WriteString(": ")
		b.Write(val)
		if !last {
			b.WriteByte(',')
		}
		b.WriteByte('\n')
		return nil
	}
	b.WriteString("{\n")
	if err := field("model_id", gv.ModelID, false); err != nil {
		return nil, err
	}
	if err := field("model", gv.Model, false); err != nil {
		return nil, err
	}
	if err := field("dimensions", gv.Dimensions, false); err != nil {
		return nil, err
	}
	b.WriteString("\"tools\": {\n")
	toolNames := slices.Sorted(maps.Keys(gv.Tools))
	for i, name := range toolNames {
		if err := field(name, gv.Tools[name], i == len(toolNames)-1); err != nil {
			return nil, err
		}
	}
	b.WriteString("},\n\"queries\": {\n")
	queries := slices.Sorted(maps.Keys(gv.Queries))
	for i, q := range queries {
		if err := field(q, gv.Queries[q], i == len(queries)-1); err != nil {
			return nil, err
		}
	}
	b.WriteString("}\n}\n")
	return b.Bytes(), nil
}
