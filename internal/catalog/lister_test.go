package catalog_test

import (
	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The daemon passes its upstream.Manager as the Syncer's lister.
var _ catalog.ToolLister = (*upstream.Manager)(nil)
