package openaichat

import (
	"math"
	"strconv"
)

// maxCostUSD is the largest cost of one request that is taken for true. A larger number is a fault of the provider, and
// it must not reach a budget.
const maxCostUSD = 1_000_000

// costMicro reads the cost of a usage, a JSON number of US dollars, as millionths of a dollar. It rounds up, so that a
// cost is never counted below what the provider said; what is left of the binary fraction is not rounded up. ok is false
// for what is no number, is negative or is above maxCostUSD: the cost counts as not reported.
func costMicro(value []byte) (micro uint64, ok bool) {
	if len(value) == 0 || (value[0] != '-' && (value[0] < '0' || value[0] > '9')) {
		return 0, false
	}
	dollars, err := strconv.ParseFloat(string(value), 64)
	if err != nil || dollars < 0 || dollars > maxCostUSD {
		return 0, false
	}
	if dollars == 0 {
		return 0, true
	}
	return uint64(max(math.Ceil(dollars*1e6-1e-6), 1)), true
}
