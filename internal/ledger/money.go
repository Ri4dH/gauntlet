package ledger

import (
	"math"
	"math/big"
	"strconv"
)

// CreditsPerUSD is the fixed exchange rate: 1 credit = $0.0001.
const CreditsPerUSD = 10_000

// ratioScale is the fixed-point scale used to apply float ratios to integer
// amounts, so results never depend on float rounding at the boundary.
const ratioScale = 1_000_000

// USDToCredits converts dollars to credits, rounding half away from zero.
// It works on the shortest decimal form of usd (the number as written in a
// config file), so 0.00015 becomes 2 credits rather than 1.4999… → 1.
func USDToCredits(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) {
		return 0
	}
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(usd, 'f', -1, 64))
	if !ok {
		return int64(math.Round(usd * CreditsPerUSD))
	}
	r.Mul(r, new(big.Rat).SetInt64(CreditsPerUSD))
	return roundRat(r)
}

// roundRat rounds a rational half away from zero, saturating at int64 bounds.
func roundRat(r *big.Rat) int64 {
	num, den := new(big.Int).Set(r.Num()), r.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	twice := new(big.Int).Mul(num, big.NewInt(2))
	twice.Add(twice, den)
	q := twice.Quo(twice, new(big.Int).Mul(den, big.NewInt(2)))
	if neg {
		q.Neg(q)
	}
	if !q.IsInt64() {
		if neg {
			return math.MinInt64
		}
		return math.MaxInt64
	}
	return q.Int64()
}

// CreditsToUSD converts credits to dollars (for display only).
func CreditsToUSD(c int64) float64 { return float64(c) / CreditsPerUSD }

// scaledRatio converts a ratio to a fixed-point integer with 6 decimals,
// using the same decimal-exact rounding as USDToCredits.
func scaledRatio(ratio float64) int64 {
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(ratio, 'f', -1, 64))
	if !ok {
		return int64(math.Round(ratio * ratioScale))
	}
	return roundRat(r.Mul(r, new(big.Rat).SetInt64(ratioScale)))
}

// CeilMul returns ceil(ratio × amount) using exact integer arithmetic on the
// ratio rounded to 6 decimal places. It is the only way the economy turns a
// float parameter into credits.
func CeilMul(ratio float64, amount int64) int64 {
	return divRound(scaledRatio(ratio), amount, true)
}

// FloorMul returns floor(ratio × amount) with the same exact arithmetic.
func FloorMul(ratio float64, amount int64) int64 {
	return divRound(scaledRatio(ratio), amount, false)
}

func divRound(r, amount int64, ceil bool) int64 {
	n := new(big.Int).Mul(big.NewInt(r), big.NewInt(amount))
	d := big.NewInt(ratioScale)
	q, m := new(big.Int).QuoRem(n, d, new(big.Int))
	if m.Sign() != 0 {
		if ceil && n.Sign() > 0 {
			q.Add(q, big.NewInt(1))
		} else if !ceil && n.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		}
	}
	if !q.IsInt64() {
		if q.Sign() > 0 {
			return math.MaxInt64
		}
		return math.MinInt64
	}
	return q.Int64()
}

// CeilDiv returns ceil(a / b) for b > 0.
func CeilDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a > 0) == (b > 0) {
		q++
	}
	return q
}
