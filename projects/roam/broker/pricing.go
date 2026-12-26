package broker

import "math"

// price is the published OpenRouter price of a model (2026-12-26) in dollars
// for one million tokens, which is also the price of one token in micro-dollars.
type price struct {
	input, output         float64
	cacheRead, cacheWrite float64 // zero: the input price
	cacheWrite1h          float64 // zero: the cacheWrite price
	// A prompt of at least longFrom tokens has the prices of long.
	longFrom int64
	long     *price
}

var prices = map[string]price{
	"anthropic/claude-sonnet-5.6": {input: 2, output: 10, cacheRead: 0.1, cacheWrite: 2.5, cacheWrite1h: 4},
	"anthropic/claude-opus-5.6":   {input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5, cacheWrite1h: 8},
	"anthropic/claude-sonnet-5.5": {input: 2, output: 10, cacheRead: 0.1, cacheWrite: 2.5, cacheWrite1h: 4},
	"anthropic/claude-opus-5.5":   {input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5, cacheWrite1h: 8},
	"anthropic/claude-sonnet-4.6": {input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75, cacheWrite1h: 6},
	"anthropic/claude-opus-4.6":   {input: 5, output: 25, cacheRead: 0.5, cacheWrite: 6.25, cacheWrite1h: 10},
	"anthropic/claude-haiku-4.5":  {input: 1, output: 5, cacheRead: 0.1, cacheWrite: 1.25, cacheWrite1h: 2},
	"openai/gpt-6.3-astra": {
		input: 8, output: 40, cacheRead: 0.4, cacheWrite: 10,
		longFrom: 272_000, long: &price{input: 16, output: 60, cacheRead: 0.8, cacheWrite: 20},
	},
	"openai/gpt-5.4": {
		input: 2.5, output: 15, cacheRead: 0.25,
		longFrom: 272_000, long: &price{input: 5, output: 22.5, cacheRead: 0.5},
	},
	"openai/gpt-5.4-mini":     {input: 0.75, output: 4.5, cacheRead: 0.075},
	"google/gemini-3.8-flash": {input: 0.825, output: 4.125, cacheRead: 0.0825, cacheWrite: 0.0417},
	"google/gemini-3.5-flash": {input: 1.5, output: 9, cacheRead: 0.15, cacheWrite: 0.0833},
	"google/gemini-3.1-pro-preview": {
		input: 2, output: 12, cacheRead: 0.2, cacheWrite: 0.375,
		longFrom: 200_000, long: &price{input: 4, output: 18, cacheRead: 0.4, cacheWrite: 0.375},
	},
	"deepseek/deepseek-v4.1-flash-1214": {input: 0.02, output: 0.1, cacheRead: 0.018},
	"deepseek/deepseek-v4-pro":          {input: 0.89, output: 1.5069, cacheRead: 0.2},
}

// fallbackPrice is for a model that is allowed but has no price here. It is not
// below any price of the table.
var fallbackPrice = price{input: 16, output: 75, cacheRead: 1.6, cacheWrite: 20, cacheWrite1h: 32}

const (
	// maxMeteredOutputTokens bounds max_tokens on metered actor calls so the
	// worst-case reservation covers the full upstream output limit.
	maxMeteredOutputTokens = 32_768
	defaultMaxTokens       = 4096
	minInputTokens         = 256
	// maxCountedTokens keeps each product far inside an int64.
	maxCountedTokens = 1 << 40
)

// tokenUsage has the Messages API counts: input has no cached tokens.
type tokenUsage struct {
	input, output, cacheRead, cacheWrite int64
	cacheWrite1h                         int64 // the part of cacheWrite with a lifetime of one hour
}

func (u tokenUsage) prompt() int64 { return u.input + u.cacheRead + u.cacheWrite }

func (u tokenUsage) valid() bool {
	for _, n := range []int64{u.input, u.output, u.cacheRead, u.cacheWrite, u.cacheWrite1h} {
		if n < 0 || n > maxCountedTokens {
			return false
		}
	}
	return u.prompt()+u.output > 0
}

// priceOf fills in the prices that the table leaves out.
func priceOf(model string, promptTokens int64) price {
	p, ok := prices[model]
	if !ok {
		p = fallbackPrice
	}
	if p.long != nil && promptTokens >= p.longFrom {
		p = *p.long
	}
	if p.cacheRead == 0 {
		p.cacheRead = p.input
	}
	if p.cacheWrite == 0 {
		p.cacheWrite = p.input
	}
	if p.cacheWrite1h == 0 {
		p.cacheWrite1h = p.cacheWrite
	}
	return p
}

// micros rounds up, but not for the error of a binary fraction.
func micros(cost float64) int64 { return int64(math.Ceil(cost - 1e-6)) }

func costMicros(model string, u tokenUsage) int64 {
	p := priceOf(model, u.prompt())
	write1h := min(u.cacheWrite1h, u.cacheWrite)
	return micros(float64(u.input)*p.input + float64(u.output)*p.output +
		float64(u.cacheRead)*p.cacheRead + float64(write1h)*p.cacheWrite1h +
		float64(u.cacheWrite-write1h)*p.cacheWrite)
}

// estimateMicros is the worst-case reservation before the call (MESH-10):
// up to 1 token per input byte at the highest input/cache-write (including 1h
// ephemeral cache) rate, plus maxTokens output tokens.
func estimateMicros(model string, bodyBytes int, maxTokens int64) int64 {
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	input := max(int64(bodyBytes), minInputTokens)
	p := priceOf(model, input)
	inputRate := max(p.input, max(p.cacheWrite, p.cacheWrite1h))
	cost := float64(input)*inputRate + float64(min(maxTokens, maxCountedTokens))*p.output
	return max(micros(cost), 1)
}
