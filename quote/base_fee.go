package quote

import (
	"math/big"

	"github.com/MeteoraAg/damm-v2-go/basefee"
)

// baseFeeHandler ports base_fee/mod.rs BaseFeeHandler for the five base fee modes.
type baseFeeHandler interface {
	// numeratorFromIncluded prices a fee-inclusive amount (exact-in and partial-fill input).
	numeratorFromIncluded(s *swapState, included uint64) (uint64, error)
	// numeratorFromExcluded prices a fee-exclusive amount (exact-out, partial-fill remainder).
	numeratorFromExcluded(s *swapState, excluded uint64) (uint64, error)
}

func newBaseFeeHandler(b basefee.BaseFee) (baseFeeHandler, error) {
	switch {
	case b.TimeScheduler != nil:
		t := b.TimeScheduler
		return timeScheduler{
			cliff: t.CliffFeeNumerator, periods: t.NumberOfPeriod, frequency: t.PeriodFrequency,
			reduction: t.ReductionFactor, exponential: b.Mode == basefee.TimeSchedulerExponential,
		}, nil
	case b.MarketCapScheduler != nil:
		m := b.MarketCapScheduler
		return marketCapScheduler{
			cliff: m.CliffFeeNumerator, periods: m.NumberOfPeriod, stepBps: m.SqrtPriceStepBps,
			expiration: m.SchedulerExpirationDuration, reduction: m.ReductionFactor,
			exponential: b.Mode == basefee.MarketCapSchedulerExponential,
		}, nil
	case b.RateLimiter != nil:
		r := b.RateLimiter
		return rateLimiter{
			cliff: r.CliffFeeNumerator, incrementBps: r.FeeIncrementBps, duration: r.MaxLimiterDuration,
			maxFeeBps: r.MaxFeeBps, reference: r.ReferenceAmount,
		}, nil
	}
	return nil, ErrInvalidPool
}

// numeratorByPeriod is the scheduler fee after period steps:
// linear: cliff - period * reduction; exponential: cliff * (1 - reduction/10_000)^period.
func numeratorByPeriod(cliff, reduction, period uint64, periods uint16, exponential bool) (uint64, error) {
	period = min(period, uint64(periods))
	if !exponential {
		r, err := mulU64(reduction, period)
		if err != nil {
			return 0, err
		}
		return subU64(cliff, r)
	}
	return feeInPeriod(cliff, reduction, uint16(period))
}

// timeScheduler ports base_fee/fee_time_scheduler.rs: one step per period_frequency after activation.
type timeScheduler struct {
	cliff, frequency, reduction uint64
	periods                     uint16
	exponential                 bool
}

func (t timeScheduler) numerator(s *swapState) (uint64, error) {
	if t.frequency == 0 {
		return t.cliff, nil
	}
	// Before activation only the whitelisted vault can swap, and quoteSwap has rejected that.
	period := (s.currentPoint - s.pool.ActivationPoint) / t.frequency
	return numeratorByPeriod(t.cliff, t.reduction, period, t.periods, t.exponential)
}

func (t timeScheduler) numeratorFromIncluded(s *swapState, _ uint64) (uint64, error) {
	return t.numerator(s)
}

func (t timeScheduler) numeratorFromExcluded(s *swapState, _ uint64) (uint64, error) {
	return t.numerator(s)
}

// marketCapScheduler ports base_fee/fee_market_cap_scheduler.rs: one step per sqrt_price_step_bps
// the pre-swap sqrt price is above init_sqrt_price, until the scheduler expires.
type marketCapScheduler struct {
	cliff, reduction    uint64
	periods             uint16
	stepBps, expiration uint32
	exponential         bool
}

func (m marketCapScheduler) numerator(s *swapState) (uint64, error) {
	expiry, err := addU64(s.pool.ActivationPoint, uint64(m.expiration))
	if err != nil {
		return 0, err
	}
	period := uint64(m.periods)
	if s.currentPoint <= expiry {
		cur := bigU128(s.pool.SqrtPrice)
		init := bigU128(s.pool.PoolFees.InitSqrtPrice)
		if cur.Cmp(init) <= 0 {
			period = 0
		} else {
			if init.Sign() == 0 || m.stepBps == 0 {
				return 0, ErrMathOverflow
			}
			// (cur - init) * 10_000 / init / step, in U256
			p := new(big.Int).Sub(cur, init)
			p.Mul(p, big.NewInt(maxBasisPoint))
			p.Quo(p, init)
			p.Quo(p, big.NewInt(int64(m.stepBps)))
			if p.Cmp(bigU64(period)) < 0 {
				period = p.Uint64()
			}
		}
	}
	return numeratorByPeriod(m.cliff, m.reduction, period, m.periods, m.exponential)
}

func (m marketCapScheduler) numeratorFromIncluded(s *swapState, _ uint64) (uint64, error) {
	return m.numerator(s)
}

func (m marketCapScheduler) numeratorFromExcluded(s *swapState, _ uint64) (uint64, error) {
	return m.numerator(s)
}

// feeInPeriod ports math/fee_math.rs get_fee_in_period: cliff * (1 - reduction/10_000)^period in Q64.64.
func feeInPeriod(cliff, reduction uint64, period uint16) (uint64, error) {
	// Without this the pow below rounds 1.0 to just under 1 and loses a unit.
	if reduction == 0 {
		return cliff, nil
	}
	bps := new(big.Int).Quo(new(big.Int).Lsh(bigU64(reduction), 64), big.NewInt(maxBasisPoint))
	base := new(big.Int).Sub(oneQ64, bps)
	if base.Sign() < 0 {
		return 0, ErrMathOverflow
	}
	p, err := powQ64(base, uint32(period))
	if err != nil {
		return 0, err
	}
	prod, err := checkU128(p.Mul(p, bigU64(cliff)))
	if err != nil {
		return 0, err
	}
	return toU64(prod.Rsh(prod, 64))
}

// powQ64 ports math/fee_math.rs pow for a base below 1, step for step; its truncating shifts decide the fee.
func powQ64(base *big.Int, exp uint32) (*big.Int, error) {
	if exp == 0 {
		return new(big.Int).Set(oneQ64), nil
	}
	// The program inverts a base >= 1 first; here reduction > 0, so the base is below 1.
	if base.Cmp(oneQ64) >= 0 {
		return nil, ErrMathOverflow
	}
	squared := new(big.Int).Set(base)
	result := new(big.Int).Set(oneQ64)
	mulShr := func(a, b *big.Int) (*big.Int, error) {
		p, err := checkU128(new(big.Int).Mul(a, b))
		if err != nil {
			return nil, err
		}
		return p.Rsh(p, 64), nil
	}
	var err error
	// exp is a u16 here, so the program's 19 bit steps cover it.
	for bit := 0; bit < 19; bit++ {
		if bit > 0 {
			if squared, err = mulShr(squared, squared); err != nil {
				return nil, err
			}
		}
		if exp&(1<<bit) != 0 {
			if result, err = mulShr(result, squared); err != nil {
				return nil, err
			}
		}
	}
	if result.Sign() == 0 {
		return nil, ErrMathOverflow
	}
	return result, nil
}

// rateLimiter ports base_fee/fee_rate_limiter.rs. While active on a B to A swap, each
// reference_amount slice pays fee_increment_bps more than the last, up to max_fee_bps.
type rateLimiter struct {
	cliff, reference    uint64
	incrementBps        uint16
	duration, maxFeeBps uint32
}

func (r rateLimiter) isApplied(s *swapState) bool {
	if r.reference == 0 && r.duration == 0 && r.maxFeeBps == 0 && r.incrementBps == 0 {
		return false
	}
	if s.dir == aToB {
		return false
	}
	// u128 in the program, so the sum cannot overflow.
	last := new(big.Int).Add(bigU64(s.pool.ActivationPoint), bigU64(uint64(r.duration)))
	return bigU64(s.currentPoint).Cmp(last) <= 0
}

func (r rateLimiter) numeratorFromIncluded(s *swapState, included uint64) (uint64, error) {
	if !r.isApplied(s) {
		return r.cliff, nil
	}
	return r.feeNumeratorFromIncluded(included)
}

func (r rateLimiter) numeratorFromExcluded(s *swapState, excluded uint64) (uint64, error) {
	if !r.isApplied(s) {
		return r.cliff, nil
	}
	return r.feeNumeratorFromExcluded(excluded)
}

// toNumerator converts bps to a fee numerator (params/fee_parameters.rs to_numerator).
func toNumerator(bps uint64) uint64 { return bps * feeDenominator / maxBasisPoint }

// maxIndex is the number of slices before the fee reaches max_fee_bps.
func (r rateLimiter) maxIndex() (uint64, error) {
	delta, err := subU64(toNumerator(uint64(r.maxFeeBps)), r.cliff)
	if err != nil {
		return 0, err
	}
	inc := toNumerator(uint64(r.incrementBps))
	if inc == 0 {
		return 0, ErrMathOverflow
	}
	return delta / inc, nil
}

// feeNumeratorFromIncluded sums the per-slice fees for an input, then converts the total
// back to one numerator. With x0 = reference, c = cliff, i = increment and
// input = x0 + a*x0 + b: fee = x0*(c + c*a + i*a*(a+1)/2) + b*(c + i*(a+1)).
func (r rateLimiter) feeNumeratorFromIncluded(input uint64) (uint64, error) {
	if input <= r.reference {
		return r.cliff, nil
	}
	if r.reference == 0 {
		return 0, ErrMathOverflow
	}
	mi, err := r.maxIndex()
	if err != nil {
		return 0, err
	}
	rest := input - r.reference
	a := bigU64(rest / r.reference)
	b := bigU64(rest % r.reference)
	c := bigU64(r.cliff)
	i := bigU64(toNumerator(uint64(r.incrementBps)))
	x0 := bigU64(r.reference)
	maxIdx := bigU64(mi)
	one, two := big.NewInt(1), big.NewInt(2)

	// sumTo(n) = c + c*n + i*n*(n+1)/2, evaluated as in the program.
	sumTo := func(n *big.Int) *big.Int {
		t := new(big.Int).Mul(i, n)
		t.Mul(t, new(big.Int).Add(n, one))
		t.Quo(t, two)
		return t.Add(t, new(big.Int).Add(c, new(big.Int).Mul(c, n)))
	}
	var feeNum *big.Int
	if a.Cmp(maxIdx) < 0 {
		next := new(big.Int).Add(c, new(big.Int).Mul(i, new(big.Int).Add(a, one)))
		feeNum = new(big.Int).Add(new(big.Int).Mul(x0, sumTo(a)), new(big.Int).Mul(b, next))
	} else {
		// Slices past maxIndex pay max_fee_bps.
		left := new(big.Int).Add(new(big.Int).Mul(new(big.Int).Sub(a, maxIdx), x0), b)
		maxFee := bigU64(toNumerator(uint64(r.maxFeeBps)))
		feeNum = new(big.Int).Add(new(big.Int).Mul(x0, sumTo(maxIdx)), left.Mul(left, maxFee))
	}
	fee, err := toU64(divRound(feeNum, big.NewInt(feeDenominator), roundUp))
	if err != nil {
		return 0, err
	}
	return mulDivU64(fee, feeDenominator, input, roundUp)
}

func (r rateLimiter) excludedFeeAmount(included uint64) (uint64, error) {
	n, err := r.feeNumeratorFromIncluded(included)
	if err != nil {
		return 0, err
	}
	ex, _, err := excludedFeeAmount(n, included)
	return ex, err
}

// checkedAmounts returns the input that reaches maxIndex, its fee-excluded amount, and
// whether that input overflowed u64 (fee_rate_limiter.rs get_checked_amounts).
func (r rateLimiter) checkedAmounts() (excluded, included uint64, overflow bool, err error) {
	mi, err := r.maxIndex()
	if err != nil {
		return 0, 0, false, err
	}
	in := new(big.Int).Mul(new(big.Int).Add(bigU64(mi), big.NewInt(1)), bigU64(r.reference))
	if in.Cmp(maxU64) <= 0 {
		included = in.Uint64()
		excluded, err = r.excludedFeeAmount(included)
		return excluded, included, false, err
	}
	excluded, err = r.excludedFeeAmount(^uint64(0))
	return excluded, ^uint64(0), true, err
}

// feeNumeratorFromExcluded solves i*in^2 - y*in + z = 0 for the input, then prices the
// remainder at the next slice's fee. Rounding can differ from exact-in, as on chain.
func (r rateLimiter) feeNumeratorFromExcluded(ex uint64) (uint64, error) {
	exRef, err := r.excludedFeeAmount(r.reference)
	if err != nil {
		return 0, err
	}
	if ex <= exRef {
		return r.cliff, nil
	}
	cex, cinc, overflow, err := r.checkedAmounts()
	if err != nil {
		return 0, err
	}
	if ex == cex {
		return r.feeNumeratorFromIncluded(cinc)
	}

	var included uint64
	if ex < cex {
		i := bigU64(toNumerator(uint64(r.incrementBps)))
		x0 := bigU64(r.reference)
		d := big.NewInt(feeDenominator)
		c := bigU64(r.cliff)
		two, four := big.NewInt(2), big.NewInt(4)

		// y = 2*d*x0 + i*x0 - 2*c*x0, z = 2*ex*d*x0
		y := new(big.Int).Mul(new(big.Int).Mul(two, d), x0)
		y.Add(y, new(big.Int).Mul(i, x0))
		y.Sub(y, new(big.Int).Mul(new(big.Int).Mul(two, c), x0))
		z := new(big.Int).Mul(new(big.Int).Mul(new(big.Int).Mul(two, bigU64(ex)), d), x0)

		disc := new(big.Int).Sub(new(big.Int).Mul(y, y), new(big.Int).Mul(new(big.Int).Mul(four, i), z))
		if disc.Sign() < 0 {
			// The program's U256 would wrap here; refuse rather than guess.
			return 0, ErrMathOverflow
		}
		first := new(big.Int).Sub(y, sqrtU256(disc))
		first.Quo(first, new(big.Int).Mul(two, i))
		aPlusOne := new(big.Int).Quo(first, x0)

		firstIn, err := toU64(first)
		if err != nil {
			return 0, err
		}
		firstEx, err := r.excludedFeeAmount(firstIn)
		if err != nil {
			return 0, err
		}
		restEx, err := subU64(ex, firstEx)
		if err != nil {
			return 0, err
		}
		restNum, err := toU64(new(big.Int).Add(c, new(big.Int).Mul(i, aPlusOne)))
		if err != nil {
			return 0, err
		}
		restIn, _, err := includedFeeAmount(restNum, restEx)
		if err != nil {
			return 0, err
		}
		if included, err = toU64(new(big.Int).Add(first, bigU64(restIn))); err != nil {
			return 0, err
		}
	} else {
		if overflow {
			return 0, ErrMathOverflow
		}
		restIn, _, err := includedFeeAmount(toNumerator(uint64(r.maxFeeBps)), ex-cex)
		if err != nil {
			return 0, err
		}
		if included, err = addU64(restIn, cinc); err != nil {
			return 0, err
		}
	}

	fee, err := subU64(included, ex)
	if err != nil {
		return 0, err
	}
	n, err := mulDivU64(fee, feeDenominator, included, roundUp)
	if err != nil {
		return 0, err
	}
	if n < r.cliff {
		return 0, ErrUndetermined
	}
	return n, nil
}
