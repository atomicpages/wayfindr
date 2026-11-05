package parity_test

import (
	"testing"

	"github.com/atomicpages/wayfindr/internal/store/golden"
)

// TestLexicalParityOnGolden compares Postgres's lexical top five with
// SQLite's for every golden query (design §7.5: parity is top-5 overlap, not
// identical order). Every name a query expects, its first included, must
// also be in Postgres's top five; the strict golden pass rate (first must be
// first) is logged.
func TestLexicalParityOnGolden(t *testing.T) {
	lite, pg := newGoldenStores(t)
	queries := golden.Queries(t)

	var sum float64
	strict := 0
	for _, q := range queries {
		ov, pgTop := compare(t, lite, pg, q, nil, "")
		sum += ov
		if len(q.Failures(pgTop)) == 0 {
			strict++
		}
	}
	mean := sum / float64(len(queries))
	t.Logf("mean top-5 overlap %.3f; postgres meets %d of %d golden expectations strictly", mean, strict, len(queries))
	if mean < minMeanOverlap {
		t.Errorf("mean top-5 overlap %.3f < %.1f", mean, minMeanOverlap)
	}
}
