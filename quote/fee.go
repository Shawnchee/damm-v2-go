package quote

import (
	"math/big"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// constants.rs mod fee.
const (
	feeDenominator    = 1_000_000_000
	maxBasisPoint     = 10_000
	maxFeeNumeratorV0 = 500_000_000 // fee version 0 caps the total fee at 50%
	maxFeeNumeratorV1 = 990_000_000 // fee version 1 caps it at 99%
)

// maxFeeNumerator ports constants.rs get_max_fee_numerator.
func maxFeeNumerator(feeVersion uint8) (uint64, error) {
	switch feeVersion {
	case 0:
		return maxFeeNumeratorV0, nil
	case 1:
		return maxFeeNumeratorV1, nil
	}
	return 0, ErrInvalidPool
}

// collectFeeMode values (state/pool.rs CollectFeeMode).
const (
	collectFeeBothToken   = 0
	collectFeeOnlyB       = 1
	collectFeeCompounding = 2
)

type tradeDirection int

const (
	aToB tradeDirection = iota
	bToA
)

type feeMode struct {
	feesOnInput  bool
	feesOnTokenA bool
	hasReferral  bool
}

// getFeeMode ports state/fee.rs FeeMode::get_fee_mode. Fees are taken from the output,
// except B to A in OnlyB and Compounding, where they come off the input (token B).
func getFeeMode(collectFeeMode uint8, dir tradeDirection, hasReferral bool) (feeMode, error) {
	switch collectFeeMode {
	case collectFeeBothToken:
		return feeMode{feesOnTokenA: dir == bToA, hasReferral: hasReferral}, nil
	case collectFeeOnlyB, collectFeeCompounding:
		return feeMode{feesOnInput: dir == bToA, hasReferral: hasReferral}, nil
	}
	return feeMode{}, ErrInvalidPool
}

type feeSplit struct {
	claiming, compounding, protocol, referral uint64
}

// splitFees ports state/fee.rs split_fees with the pool's own percentages: protocol takes
// its share, compounding_fee_bps of the rest stays in the pool, and the referrer gets a
// share of the protocol fee.
func splitFees(f *cp_amm.PoolFeesStruct, fee uint64, hasReferral bool) (feeSplit, error) {
	protocol, err := mulDivU64(fee, uint64(f.ProtocolFeePercent), 100, roundDown)
	if err != nil {
		return feeSplit{}, err
	}
	trading, err := subU64(fee, protocol)
	if err != nil {
		return feeSplit{}, err
	}
	s := feeSplit{claiming: trading}
	if f.CompoundingFeeBps > 0 {
		if s.compounding, err = mulDivU64(trading, uint64(f.CompoundingFeeBps), maxBasisPoint, roundDown); err != nil {
			return feeSplit{}, err
		}
		if s.claiming, err = subU64(trading, s.compounding); err != nil {
			return feeSplit{}, err
		}
	}
	if hasReferral {
		if s.referral, err = mulDivU64(protocol, uint64(f.ReferralFeePercent), 100, roundDown); err != nil {
			return feeSplit{}, err
		}
	}
	if s.protocol, err = subU64(protocol, s.referral); err != nil {
		return feeSplit{}, err
	}
	return s, nil
}

// excludedFeeAmount takes the fee out of an amount; the fee rounds up (fee.rs get_excluded_fee_amount).
func excludedFeeAmount(numerator, included uint64) (excluded, fee uint64, err error) {
	if fee, err = mulDivU64(included, numerator, feeDenominator, roundUp); err != nil {
		return 0, 0, err
	}
	excluded, err = subU64(included, fee)
	return excluded, fee, err
}

// includedFeeAmount grosses an amount up by the fee, rounding up (fee.rs get_included_fee_amount).
func includedFeeAmount(numerator, excluded uint64) (included, fee uint64, err error) {
	den, err := subU64(feeDenominator, numerator)
	if err != nil {
		return 0, 0, err
	}
	if included, err = mulDivU64(excluded, feeDenominator, den, roundUp); err != nil {
		return 0, 0, err
	}
	fee, err = subU64(included, excluded)
	return included, fee, err
}

// feeOnAmount ports fee.rs get_fee_on_amount: the amount after fee, and the fee split.
func feeOnAmount(f *cp_amm.PoolFeesStruct, numerator, amount uint64, hasReferral bool) (uint64, feeSplit, error) {
	excluded, fee, err := excludedFeeAmount(numerator, amount)
	if err != nil {
		return 0, feeSplit{}, err
	}
	split, err := splitFees(f, fee, hasReferral)
	return excluded, split, err
}

// variableFee ports fee.rs DynamicFeeStruct::get_variable_fee:
// ceil((volatility_accumulator * bin_step)^2 * variable_fee_control / 1e11), in checked u128.
// It reads the stored accumulator; the program's pre-swap update does not change it.
func variableFee(d *cp_amm.DynamicFeeStruct) (*big.Int, error) {
	if d.Initialized == 0 {
		return new(big.Int), nil
	}
	x, err := checkU128(new(big.Int).Mul(bigU128(d.VolatilityAccumulator), big.NewInt(int64(d.BinStep))))
	if err != nil {
		return nil, err
	}
	if x, err = checkU128(x.Mul(x, x)); err != nil {
		return nil, err
	}
	if x, err = checkU128(x.Mul(x, bigU64(uint64(d.VariableFeeControl)))); err != nil {
		return nil, err
	}
	if x, err = checkU128(x.Add(x, big.NewInt(99_999_999_999))); err != nil {
		return nil, err
	}
	return x.Quo(x, big.NewInt(100_000_000_000)), nil
}

// totalFeeNumerator adds the dynamic fee to the base fee and caps it (fee.rs get_total_fee_numerator).
func totalFeeNumerator(f *cp_amm.PoolFeesStruct, base, maxFee uint64) (uint64, error) {
	v, err := variableFee(&f.DynamicFee)
	if err != nil {
		return 0, err
	}
	total, err := toU64(v.Add(v, bigU64(base)))
	if err != nil {
		return 0, err
	}
	return min(total, maxFee), nil
}
