package quote

import (
	"math/big"
)

// curve ports liquidity_handler/mod.rs LiquidityHandler: the swap curve of a pool.
// Concentrated pools trade on sqrt prices inside [min, max]; compounding pools are
// constant product (x * y = k) on their reserves.
type curve interface {
	// fromAmountIn: output and next sqrt price for an input. Fails past the price range.
	fromAmountIn(dir tradeDirection, in uint64) (out uint64, next *big.Int, err error)
	// fromPartialAmountIn: as fromAmountIn, but stops at the range end and reports what is left.
	fromPartialAmountIn(dir tradeDirection, in uint64) (out uint64, next *big.Int, left uint64, err error)
	// fromAmountOut: input and next sqrt price for an output. Fails past the price range.
	fromAmountOut(dir tradeDirection, out uint64) (in uint64, next *big.Int, err error)
	// reserves are the token amounts the program writes when it upgrades a layout V0 pool.
	reserves(storedA, storedB uint64) (a, b uint64, err error)
	// nextSqrtPrice is the stored price after the swap, given the new reserves.
	nextSqrtPrice(swapNext *big.Int, a, b uint64) (*big.Int, error)
}

// concentrated ports liquidity_handler/concentrated_liquidity.rs.
type concentrated struct {
	sqrtMin, sqrtMax, sqrtPrice, liquidity *big.Int
}

func (c concentrated) fromAmountIn(dir tradeDirection, in uint64) (uint64, *big.Int, error) {
	next, err := c.nextFromInput(in, dir == aToB)
	if err != nil {
		return 0, nil, err
	}
	if dir == aToB {
		if next.Cmp(c.sqrtMin) < 0 {
			return 0, nil, ErrPriceRangeViolation
		}
		out, err := deltaB(next, c.sqrtPrice, c.liquidity, roundDown)
		return out, next, err
	}
	if next.Cmp(c.sqrtMax) > 0 {
		return 0, nil, ErrPriceRangeViolation
	}
	out, err := deltaA(c.sqrtPrice, next, c.liquidity, roundDown)
	return out, next, err
}

func (c concentrated) fromPartialAmountIn(dir tradeDirection, in uint64) (uint64, *big.Int, uint64, error) {
	// The most input the range can take; past it the price stops at the range end.
	var maxIn *big.Int
	var err error
	if dir == aToB {
		maxIn, err = deltaAUnchecked(c.sqrtMin, c.sqrtPrice, c.liquidity, roundUp)
	} else {
		maxIn, err = deltaBUnchecked(c.sqrtPrice, c.sqrtMax, c.liquidity, roundUp)
	}
	if err != nil {
		return 0, nil, 0, err
	}
	consumed := in
	var next *big.Int
	if bigU64(in).Cmp(maxIn) >= 0 {
		consumed = maxIn.Uint64()
		next = c.sqrtMin
		if dir == bToA {
			next = c.sqrtMax
		}
	} else if next, err = c.nextFromInput(in, dir == aToB); err != nil {
		return 0, nil, 0, err
	}
	var out uint64
	if dir == aToB {
		out, err = deltaB(next, c.sqrtPrice, c.liquidity, roundDown)
	} else {
		out, err = deltaA(c.sqrtPrice, next, c.liquidity, roundDown)
	}
	if err != nil {
		return 0, nil, 0, err
	}
	return out, next, in - consumed, nil
}

func (c concentrated) fromAmountOut(dir tradeDirection, out uint64) (uint64, *big.Int, error) {
	next, err := c.nextFromOutput(out, dir == aToB)
	if err != nil {
		return 0, nil, err
	}
	if dir == aToB {
		if next.Cmp(c.sqrtMin) < 0 {
			return 0, nil, ErrPriceRangeViolation
		}
		in, err := deltaA(next, c.sqrtPrice, c.liquidity, roundUp)
		return in, next, err
	}
	if next.Cmp(c.sqrtMax) > 0 {
		return 0, nil, ErrPriceRangeViolation
	}
	in, err := deltaB(c.sqrtPrice, next, c.liquidity, roundUp)
	return in, next, err
}

func (c concentrated) reserves(_, _ uint64) (uint64, uint64, error) {
	a, err := deltaA(c.sqrtPrice, c.sqrtMax, c.liquidity, roundUp)
	if err != nil {
		return 0, 0, err
	}
	b, err := deltaB(c.sqrtMin, c.sqrtPrice, c.liquidity, roundUp)
	return a, b, err
}

func (c concentrated) nextSqrtPrice(swapNext *big.Int, _, _ uint64) (*big.Int, error) {
	return swapNext, nil
}

// The program asserts a positive price and liquidity; a failed assert aborts the swap.
func (c concentrated) checkCurve() error {
	if c.sqrtPrice.Sign() <= 0 || c.liquidity.Sign() <= 0 {
		return ErrMathOverflow
	}
	return nil
}

// nextFromInput ports get_next_sqrt_price_from_input. A in rounds the price up, B in rounds it down,
// so the pool never gives out more than the curve allows.
func (c concentrated) nextFromInput(in uint64, aForB bool) (*big.Int, error) {
	if err := c.checkCurve(); err != nil {
		return nil, err
	}
	if in == 0 {
		return c.sqrtPrice, nil
	}
	if aForB {
		// L * P / (L + in * P), rounded up
		den := new(big.Int).Add(c.liquidity, new(big.Int).Mul(bigU64(in), c.sqrtPrice))
		r, err := mulDivU256(c.liquidity, c.sqrtPrice, den, roundUp)
		if err != nil {
			return nil, err
		}
		return checkU128(r)
	}
	// P + (in << 128) / L
	q := new(big.Int).Quo(new(big.Int).Lsh(bigU64(in), 128), c.liquidity)
	return checkU128(q.Add(q, c.sqrtPrice))
}

// nextFromOutput ports get_next_sqrt_price_from_output, rounding against the trader.
func (c concentrated) nextFromOutput(out uint64, aForB bool) (*big.Int, error) {
	if err := c.checkCurve(); err != nil {
		return nil, err
	}
	if out == 0 {
		return c.sqrtPrice, nil
	}
	if aForB {
		// P - ceil((out << 128) / L)
		q := divRound(new(big.Int).Lsh(bigU64(out), 128), c.liquidity, roundUp)
		return checkU128(q.Sub(c.sqrtPrice, q))
	}
	// L * P / (L - out * P), rounded up
	den := new(big.Int).Sub(c.liquidity, new(big.Int).Mul(bigU64(out), c.sqrtPrice))
	if den.Sign() < 0 {
		return nil, ErrMathOverflow
	}
	r, err := mulDivU256(c.liquidity, c.sqrtPrice, den, roundUp)
	if err != nil {
		return nil, err
	}
	return checkU128(r)
}

// deltaAUnchecked is L * (upper - lower) / (lower * upper): token A between two sqrt prices.
func deltaAUnchecked(lower, upper, liq *big.Int, r rounding) (*big.Int, error) {
	// The program subtracts in raw u128 with overflow checks on, so a reversed range aborts.
	diff := new(big.Int).Sub(upper, lower)
	if diff.Sign() < 0 {
		return nil, ErrMathOverflow
	}
	den := new(big.Int).Mul(lower, upper)
	if den.Sign() == 0 {
		return nil, ErrMathOverflow
	}
	return mulDivU256(liq, diff, den, r)
}

func deltaA(lower, upper, liq *big.Int, r rounding) (uint64, error) {
	v, err := deltaAUnchecked(lower, upper, liq, r)
	if err != nil {
		return 0, err
	}
	return toU64(v)
}

// deltaBUnchecked is L * (upper - lower) / 2^128: token B between two sqrt prices.
func deltaBUnchecked(lower, upper, liq *big.Int, r rounding) (*big.Int, error) {
	diff := new(big.Int).Sub(upper, lower)
	if diff.Sign() < 0 {
		return nil, ErrMathOverflow
	}
	return divRound(new(big.Int).Mul(liq, diff), new(big.Int).Lsh(big.NewInt(1), 128), r), nil
}

func deltaB(lower, upper, liq *big.Int, r rounding) (uint64, error) {
	v, err := deltaBUnchecked(lower, upper, liq, r)
	if err != nil {
		return 0, err
	}
	return toU64(v)
}

// compounding ports liquidity_handler/compounding_liquidity.rs: constant product on the reserves.
// It has no price range, so a partial fill never stops early.
type compounding struct {
	a, b uint64
}

func (c compounding) fromAmountIn(dir tradeDirection, in uint64) (uint64, *big.Int, error) {
	// out = reserve_out * in / (reserve_in + in)
	resIn, resOut := c.a, c.b
	if dir == bToA {
		resIn, resOut = c.b, c.a
	}
	den, err := addU64(resIn, in)
	if err != nil {
		return 0, nil, err
	}
	out, err := mulDivU64(resOut, in, den, roundDown)
	// The price comes from the reserves after the swap (nextSqrtPrice).
	return out, new(big.Int), err
}

func (c compounding) fromPartialAmountIn(dir tradeDirection, in uint64) (uint64, *big.Int, uint64, error) {
	out, next, err := c.fromAmountIn(dir, in)
	return out, next, 0, err
}

func (c compounding) fromAmountOut(dir tradeDirection, out uint64) (uint64, *big.Int, error) {
	// in = reserve_in * out / (reserve_out - out), rounded up
	resIn, resOut := c.a, c.b
	if dir == bToA {
		resIn, resOut = c.b, c.a
	}
	den, err := subU64(resOut, out)
	if err != nil {
		return 0, nil, err
	}
	in, err := mulDivU64(resIn, out, den, roundUp)
	return in, new(big.Int), err
}

func (c compounding) reserves(storedA, storedB uint64) (uint64, uint64, error) {
	return storedA, storedB, nil
}

// nextSqrtPrice is sqrt((b << 128) / a), rounded down (get_sqrt_price_from_amounts).
func (c compounding) nextSqrtPrice(_ *big.Int, a, b uint64) (*big.Int, error) {
	if a == 0 {
		return nil, ErrMathOverflow
	}
	price := new(big.Int).Quo(new(big.Int).Lsh(bigU64(b), 128), bigU64(a))
	return checkU128(sqrtU256(price))
}
