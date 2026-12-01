package repository

import (
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Corrupt journal entries must never be applied as usage. The DB apply path
// only folds events that pass validQuotaEvent; zero/NaN/Inf cost, a missing
// row id, a zero timestamp, or an Invalid flag each have to be rejected.
func TestValidQuotaEventRejectsCorruptEntries(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()
	valid := service.QuotaUsageEvent{ID: "1-0", MS: 1, Seq: 0, RowID: 7, Cost: 0.5, At: at}
	require.True(t, validQuotaEvent(valid))

	cases := map[string]service.QuotaUsageEvent{
		"invalid flag":  {ID: "1-0", MS: 1, RowID: 7, Cost: 0.5, At: at, Invalid: true},
		"zero row id":   {ID: "1-0", MS: 1, RowID: 0, Cost: 0.5, At: at},
		"negative row":  {ID: "1-0", MS: 1, RowID: -3, Cost: 0.5, At: at},
		"zero cost":     {ID: "1-0", MS: 1, RowID: 7, Cost: 0, At: at},
		"negative cost": {ID: "1-0", MS: 1, RowID: 7, Cost: -1, At: at},
		"NaN cost":      {ID: "1-0", MS: 1, RowID: 7, Cost: math.NaN(), At: at},
		"+Inf cost":     {ID: "1-0", MS: 1, RowID: 7, Cost: math.Inf(1), At: at},
		"zero time":     {ID: "1-0", MS: 1, RowID: 7, Cost: 0.5},
	}
	for name, event := range cases {
		require.False(t, validQuotaEvent(event), name)
	}
}
