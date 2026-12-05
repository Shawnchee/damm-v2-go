package quote

import (
	"math/big"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// swapState is what one swap reads: the pool, its curve and fee handlers, and the clock.
type swapState struct {
	pool         *cp_amm.Pool
	curve        curve
	baseFee      baseFeeHandler
	mode         feeMode
	dir          tradeDirection
	currentPoint uint64
	maxFee       uint64
	// reserveA and reserveB are the token amounts before the swap, after any layout upgrade.
	reserveA, reserveB uint64
	// sqrtPriceRef and volatilityRef are the dynamic fee references after the pre-swap update.
	sqrtPriceRef, volatilityRef *big.Int
}

// swapResult mirrors state/pool.rs SwapResult2.
type swapResult struct {
	includedFeeInputAmount uint64
	excludedFeeInputAmount uint64
	amountLeft             uint64
	outputAmount           uint64
	nextSqrtPrice          *big.Int
	fees                   feeSplit
	rateLimited            bool
}

func (s *swapState) numeratorFromIncluded(amount uint64) (uint64, error) {
	base, err := s.baseFee.numeratorFromIncluded(s, amount)
	if err != nil {
		return 0, err
	}
	return totalFeeNumerator(&s.pool.PoolFees, base, s.maxFee)
}

func (s *swapState) numeratorFromExcluded(amount uint64) (uint64, error) {
	base, err := s.baseFee.numeratorFromExcluded(s, amount)
	if err != nil {
		return 0, err
	}
	return totalFeeNumerator(&s.pool.PoolFees, base, s.maxFee)
}

// grossUp adds the fee to an amount and splits it (the fee-on-input paths of exact out and partial fill).
func (s *swapState) grossUp(excluded uint64) (uint64, feeSplit, error) {
	n, err := s.numeratorFromExcluded(excluded)
	if err != nil {
		return 0, feeSplit{}, err
	}
	included, fee, err := includedFeeAmount(n, excluded)
	if err != nil {
		return 0, feeSplit{}, err
	}
	split, err := splitFees(&s.pool.PoolFees, fee, s.mode.hasReferral)
	return included, split, err
}

// exactIn ports pool.rs get_swap_result_from_exact_input. The fee rate is priced once on the
// input and charged on the input or the output, depending on the fee mode.
func (s *swapState) exactIn(amountIn uint64) (swapResult, error) {
	n, err := s.numeratorFromIncluded(amountIn)
	if err != nil {
		return swapResult{}, err
	}
	r := swapResult{includedFeeInputAmount: amountIn, excludedFeeInputAmount: amountIn}
	if s.mode.feesOnInput {
		if r.excludedFeeInputAmount, r.fees, err = feeOnAmount(&s.pool.PoolFees, n, amountIn, s.mode.hasReferral); err != nil {
			return swapResult{}, err
		}
	}
	out, next, err := s.curve.fromAmountIn(s.dir, r.excludedFeeInputAmount)
	if err != nil {
		return swapResult{}, err
	}
	r.outputAmount, r.nextSqrtPrice = out, next
	if !s.mode.feesOnInput {
		if r.outputAmount, r.fees, err = feeOnAmount(&s.pool.PoolFees, n, out, s.mode.hasReferral); err != nil {
			return swapResult{}, err
		}
	}
	return r, nil
}

// partialFill ports pool.rs get_swap_result_from_partial_input. If the range ends first, only
// the consumed part is charged, and an input fee is re-priced on that part.
func (s *swapState) partialFill(amountIn uint64) (swapResult, error) {
	n, err := s.numeratorFromIncluded(amountIn)
	if err != nil {
		return swapResult{}, err
	}
	r := swapResult{includedFeeInputAmount: amountIn, excludedFeeInputAmount: amountIn}
	if s.mode.feesOnInput {
		if r.excludedFeeInputAmount, r.fees, err = feeOnAmount(&s.pool.PoolFees, n, amountIn, s.mode.hasReferral); err != nil {
			return swapResult{}, err
		}
	}
	out, next, left, err := s.curve.fromPartialAmountIn(s.dir, r.excludedFeeInputAmount)
	if err != nil {
		return swapResult{}, err
	}
	r.outputAmount, r.nextSqrtPrice, r.amountLeft = out, next, left
	if left > 0 {
		if r.excludedFeeInputAmount, err = subU64(r.excludedFeeInputAmount, left); err != nil {
			return swapResult{}, err
		}
		r.includedFeeInputAmount = r.excludedFeeInputAmount
		if s.mode.feesOnInput {
			if r.includedFeeInputAmount, r.fees, err = s.grossUp(r.excludedFeeInputAmount); err != nil {
				return swapResult{}, err
			}
		}
	}
	if !s.mode.feesOnInput {
		// Priced at the rate for the full input, as on chain.
		if r.outputAmount, r.fees, err = feeOnAmount(&s.pool.PoolFees, n, out, s.mode.hasReferral); err != nil {
			return swapResult{}, err
		}
	}
	return r, nil
}

// exactOut ports pool.rs get_swap_result_from_exact_output: gross up the output by the fee
// (fees on output), find the input on the curve, then gross that up (fees on input).
func (s *swapState) exactOut(amountOut uint64) (swapResult, error) {
	r := swapResult{outputAmount: amountOut}
	includedOut := amountOut
	var err error
	if !s.mode.feesOnInput {
		if includedOut, r.fees, err = s.grossUp(amountOut); err != nil {
			return swapResult{}, err
		}
	}
	in, next, err := s.curve.fromAmountOut(s.dir, includedOut)
	if err != nil {
		return swapResult{}, err
	}
	r.excludedFeeInputAmount, r.includedFeeInputAmount, r.nextSqrtPrice = in, in, next
	if s.mode.feesOnInput {
		if r.includedFeeInputAmount, r.fees, err = s.grossUp(in); err != nil {
			return swapResult{}, err
		}
	}
	return r, nil
}

// apply ports pool.rs apply_swap_result: the program updates the pool after the swap and
// fails the whole swap if any step overflows. It sets the final sqrt price, which for a
// compounding pool comes from the new reserves.
func (s *swapState) apply(r *swapResult) error {
	if s.pool.Liquidity.Hi == 0 && s.pool.Liquidity.Lo == 0 {
		// fee per liquidity divides by it
		return ErrMathOverflow
	}
	trading, err := addU64(r.fees.claiming, r.fees.compounding)
	if err != nil {
		return err
	}
	protocolBefore := s.pool.ProtocolBFee
	if s.mode.feesOnTokenA {
		protocolBefore = s.pool.ProtocolAFee
	}
	if _, err := addU64(protocolBefore, r.fees.protocol); err != nil {
		return err
	}
	includedOut := r.outputAmount
	if !s.mode.feesOnInput {
		for _, f := range []uint64{trading, r.fees.protocol, r.fees.referral} {
			if includedOut, err = addU64(includedOut, f); err != nil {
				return err
			}
		}
	}
	a, b := s.reserveA, s.reserveB
	if s.dir == aToB {
		if a, err = addU64(a, r.excludedFeeInputAmount); err != nil {
			return err
		}
		if b, err = subU64(b, includedOut); err != nil {
			return err
		}
	} else {
		if b, err = addU64(b, r.excludedFeeInputAmount); err != nil {
			return err
		}
		if a, err = subU64(a, includedOut); err != nil {
			return err
		}
	}
	// Compounding fees stay in the pool as token B.
	if b, err = addU64(b, r.fees.compounding); err != nil {
		return err
	}
	next, err := s.curve.nextSqrtPrice(r.nextSqrtPrice, a, b)
	if err != nil {
		return err
	}
	if err := s.updateVolatility(next); err != nil {
		return err
	}
	r.nextSqrtPrice = next
	return nil
}

// updateReferences ports fee.rs update_references, the pre-swap dynamic fee step. It moves
// the references only; the fee this swap pays reads the stored accumulator.
func (s *swapState) updateReferences(timestamp uint64) error {
	d := &s.pool.PoolFees.DynamicFee
	s.sqrtPriceRef, s.volatilityRef = bigU128(d.SqrtPriceReference), bigU128(d.VolatilityReference)
	if d.Initialized == 0 {
		return nil
	}
	elapsed := uint64(0)
	if timestamp > d.LastUpdateTimestamp {
		elapsed = timestamp - d.LastUpdateTimestamp
	}
	if elapsed < uint64(d.FilterPeriod) {
		return nil
	}
	s.sqrtPriceRef = bigU128(s.pool.SqrtPrice)
	if elapsed >= uint64(d.DecayPeriod) {
		s.volatilityRef = new(big.Int)
		return nil
	}
	v, err := checkU128(new(big.Int).Mul(bigU128(d.VolatilityAccumulator), big.NewInt(int64(d.ReductionFactor))))
	if err != nil {
		return err
	}
	s.volatilityRef = v.Quo(v, big.NewInt(maxBasisPoint))
	return nil
}

// updateVolatility ports the checked steps of pool.rs update_post_swap. Its results are
// not part of the quote, but an overflow there fails the swap.
func (s *swapState) updateVolatility(next *big.Int) error {
	d := &s.pool.PoolFees.DynamicFee
	if d.Initialized == 0 {
		return nil
	}
	step := bigU128(d.BinStepU128)
	delta, err := deltaBinID(step, next, s.sqrtPriceRef)
	if err != nil {
		return err
	}
	if _, err := checkU128(delta.Mul(delta, big.NewInt(maxBasisPoint))); err != nil {
		return err
	}
	if _, err := checkU128(delta.Add(delta, s.volatilityRef)); err != nil {
		return err
	}
	_, err = deltaBinID(step, bigU128(s.pool.SqrtPrice), next)
	return err
}

// deltaBinID ports fee.rs get_delta_bin_id: 2 * (upper/lower - 1) / bin_step, in Q64.64.
func deltaBinID(binStep, p1, p2 *big.Int) (*big.Int, error) {
	upper, lower := p1, p2
	if p2.Cmp(p1) >= 0 {
		upper, lower = p2, p1
	}
	ratio, err := shlDiv(upper, lower, 64, roundDown)
	if err != nil {
		return nil, err
	}
	if binStep.Sign() == 0 {
		return nil, ErrMathOverflow
	}
	d := ratio.Sub(ratio, oneQ64)
	d.Quo(d, binStep)
	return checkU128(d.Mul(d, big.NewInt(2)))
}
