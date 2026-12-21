package agent

import (
	"slices"

	"github.com/openai/openai-go/v4/responses"
)

// Usage accumulates token counts and estimated cost across both passes.
type Usage struct {
	InputTokens              int64
	OutputTokens             int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
	cost                     float64
	unpriced                 []string
}

// Standard USD per million tokens, https://developers.openai.com/api/docs/pricing
type modelPrice struct{ input, output, cacheRead float64 }

var modelPrices = map[string]modelPrice{
	"gpt-6.3-astra": {8, 40, 0.40},
	"gpt-6.2-sol":   {2, 10, 0.10},
	"gpt-6.1-terra": {1, 5, 0.05},
	"gpt-6-luna":    {0.10, 0.50, 0.01},
}

func (u *Usage) add(model string, call responses.ResponseUsage) {
	details := call.InputTokensDetails
	u.InputTokens += call.InputTokens
	u.OutputTokens += call.OutputTokens
	u.CacheCreationInputTokens += details.CacheWriteTokens
	u.CacheReadInputTokens += details.CachedTokens

	price, ok := modelPrices[model]
	if !ok {
		if !slices.Contains(u.unpriced, model) {
			u.unpriced = append(u.unpriced, model)
		}
		return
	}
	// Long-context rates apply per request, including cached input.
	if call.InputTokens > 272000 {
		price.input *= 2
		price.cacheRead *= 2
		price.output *= 1.5
	}
	// The input total already includes cache reads and writes. 30m and
	// 12h writes cost 1.25x and 2.5x the uncached input rate, respectively.
	ordinary := call.InputTokens - details.CachedTokens - details.CacheWriteTokens
	longWrites := details.CacheWriteTokensDetails.Ttl12hTokens
	shortWrites := details.CacheWriteTokens - longWrites
	u.cost += ((float64(ordinary)+1.25*float64(shortWrites)+2.5*float64(longWrites))*price.input +
		float64(details.CachedTokens)*price.cacheRead + float64(call.OutputTokens)*price.output) / 1_000_000
}

// Cost excludes unpriced models and returns their names in first-seen order.
func (u *Usage) Cost() (usd float64, unpriced []string) {
	return u.cost, u.unpriced
}
