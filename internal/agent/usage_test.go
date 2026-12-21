package agent

import (
	"math"
	"slices"
	"testing"

	"github.com/openai/openai-go/v4/responses"
)

func tokens(input, output, write, read int64) responses.ResponseUsage {
	return responses.ResponseUsage{
		InputTokens: input, OutputTokens: output,
		InputTokensDetails: responses.ResponseUsageInputTokensDetails{
			CachedTokens: read, CacheWriteTokens: write,
		},
	}
}

func TestUsageCostPricesEachCallByItsModel(t *testing.T) {
	var u Usage
	u.add("gpt-6.2-sol", tokens(200_000, 10_000, 0, 100_000))
	call := tokens(200_000, 50_000, 30_000, 10_000)
	call.InputTokensDetails.CacheWriteTokensDetails.Ttl12hTokens = 10_000
	u.add("gpt-6.3-astra", call)
	cost, unpriced := u.Cost()
	// Input includes the cached tokens. The sum crosses the long context
	// threshold while neither request does.
	want := (0.2 + 0.1 + 0.01) + (1.28 + 2.0 + 0.2 + 0.2 + 0.004)
	if math.Abs(cost-want) > 1e-9 || len(unpriced) > 0 {
		t.Errorf("cost = %.6f, want %.6f, unpriced = %v", cost, want, unpriced)
	}
	if u.InputTokens != 400_000 || u.OutputTokens != 60_000 ||
		u.CacheCreationInputTokens != 30_000 || u.CacheReadInputTokens != 110_000 {
		t.Errorf("token totals = %+v", u)
	}
}

func TestUsageLongContext(t *testing.T) {
	var u Usage
	u.add("gpt-6.2-sol", tokens(300_000, 10_000, 0, 100_000))
	cost, _ := u.Cost()
	if want := 0.8 + 0.15 + 0.02; math.Abs(cost-want) > 1e-9 {
		t.Errorf("cost = %.6f, want %.6f", cost, want)
	}
}

func TestUsageCostReportsUnpricedModels(t *testing.T) {
	var u Usage
	u.add("gpt-6.2-sol", tokens(100_000, 0, 0, 0))
	u.add("unknown", tokens(500, 500, 0, 0))
	u.add("unknown", tokens(500, 500, 0, 0))
	cost, unpriced := u.Cost()
	if math.Abs(cost-0.2) > 1e-9 || !slices.Equal(unpriced, []string{"unknown"}) || u.InputTokens != 101_000 {
		t.Errorf("got %.6f, unpriced %v, tokens %d", cost, unpriced, u.InputTokens)
	}
}
