// Package basefee decodes and encodes the DAMM v2 base fee, whose bytes depend on the fee mode.
//
// A pool stores its base fee as 32 pod-aligned bytes (Pool.PoolFees.BaseFee.BaseFeeInfo).
// Pool creation takes it as 27 Borsh bytes (BaseFeeParameters). The fields are the same;
// only the layout differs. Both formats follow the program's base_fee module.
package basefee

import (
	"encoding/binary"
	"errors"
	"fmt"

	bin "github.com/gagliardetto/binary"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// Mode is the base fee mode (state/fee.rs BaseFeeMode).
type Mode uint8

const (
	// TimeSchedulerLinear lowers the fee by a fixed step each period after activation.
	TimeSchedulerLinear Mode = 0
	// TimeSchedulerExponential lowers the fee by a fixed percentage each period after activation.
	TimeSchedulerExponential Mode = 1
	// RateLimiter raises the fee with the trade size for a while after activation.
	// New pools cannot use it; existing pools still do.
	RateLimiter Mode = 2
	// MarketCapSchedulerLinear lowers the fee by a fixed step each time the price rises one step.
	MarketCapSchedulerLinear Mode = 3
	// MarketCapSchedulerExponential lowers the fee by a fixed percentage each time the price rises one step.
	MarketCapSchedulerExponential Mode = 4
)

// ErrInvalidBaseFee is returned for an unknown mode or a BaseFee whose fields do not match its mode.
var ErrInvalidBaseFee = errors.New("damm base fee: invalid base fee")

// BaseFee is a decoded base fee. Mode says which one of the three fields is set; the others are nil.
type BaseFee struct {
	Mode               Mode
	TimeScheduler      *cp_amm.BorshFeeTimeScheduler
	RateLimiter        *cp_amm.BorshFeeRateLimiter
	MarketCapScheduler *cp_amm.BorshFeeMarketCapScheduler
}

// Pod-aligned layout: cliff_fee_numerator u64 at 0, mode at 8, padding to 14, then the mode's
// fields (base_fee/fee_time_scheduler.rs, fee_rate_limiter.rs, fee_market_cap_scheduler.rs).
const podModeOffset = 8

// DecodePool decodes the 32-byte base fee stored in a pool.
func DecodePool(info cp_amm.BaseFeeInfo) (BaseFee, error) {
	d := info.Data[:]
	le := binary.LittleEndian
	cliff := le.Uint64(d[0:])
	mode := Mode(d[podModeOffset])
	b := BaseFee{Mode: mode}
	switch mode {
	case TimeSchedulerLinear, TimeSchedulerExponential:
		b.TimeScheduler = &cp_amm.BorshFeeTimeScheduler{
			CliffFeeNumerator: cliff,
			NumberOfPeriod:    le.Uint16(d[14:]),
			PeriodFrequency:   le.Uint64(d[16:]),
			ReductionFactor:   le.Uint64(d[24:]),
			BaseFeeMode:       uint8(mode),
		}
	case RateLimiter:
		b.RateLimiter = &cp_amm.BorshFeeRateLimiter{
			CliffFeeNumerator:  cliff,
			FeeIncrementBps:    le.Uint16(d[14:]),
			MaxLimiterDuration: le.Uint32(d[16:]),
			MaxFeeBps:          le.Uint32(d[20:]),
			ReferenceAmount:    le.Uint64(d[24:]),
			BaseFeeMode:        uint8(mode),
		}
	case MarketCapSchedulerLinear, MarketCapSchedulerExponential:
		b.MarketCapScheduler = &cp_amm.BorshFeeMarketCapScheduler{
			CliffFeeNumerator:           cliff,
			NumberOfPeriod:              le.Uint16(d[14:]),
			SqrtPriceStepBps:            le.Uint32(d[16:]),
			SchedulerExpirationDuration: le.Uint32(d[20:]),
			ReductionFactor:             le.Uint64(d[24:]),
			BaseFeeMode:                 uint8(mode),
		}
	default:
		return BaseFee{}, fmt.Errorf("%w: mode %d", ErrInvalidBaseFee, mode)
	}
	return b, nil
}

// In the 27 Borsh bytes the mode is the last field (base_fee_serde.rs BASE_FEE_MODE_OFFSET).
const borshModeOffset = 26

// DecodeParameters decodes the 27-byte base fee that pool creation takes.
func DecodeParameters(p cp_amm.BaseFeeParameters) (BaseFee, error) {
	mode := Mode(p.Data[borshModeOffset])
	b := BaseFee{Mode: mode}
	var target any
	switch mode {
	case TimeSchedulerLinear, TimeSchedulerExponential:
		b.TimeScheduler = new(cp_amm.BorshFeeTimeScheduler)
		target = b.TimeScheduler
	case RateLimiter:
		b.RateLimiter = new(cp_amm.BorshFeeRateLimiter)
		target = b.RateLimiter
	case MarketCapSchedulerLinear, MarketCapSchedulerExponential:
		b.MarketCapScheduler = new(cp_amm.BorshFeeMarketCapScheduler)
		target = b.MarketCapScheduler
	default:
		return BaseFee{}, fmt.Errorf("%w: mode %d", ErrInvalidBaseFee, mode)
	}
	if err := bin.NewBorshDecoder(p.Data[:]).Decode(target); err != nil {
		return BaseFee{}, fmt.Errorf("%w: %w", ErrInvalidBaseFee, err)
	}
	return b, nil
}

// Parameters encodes b as the 27-byte base fee that pool creation takes. The set field's
// BaseFeeMode must equal Mode.
func (b BaseFee) Parameters() (cp_amm.BaseFeeParameters, error) {
	var v any
	var inner uint8
	switch {
	case (b.Mode == TimeSchedulerLinear || b.Mode == TimeSchedulerExponential) && b.TimeScheduler != nil:
		v, inner = b.TimeScheduler, b.TimeScheduler.BaseFeeMode
	case b.Mode == RateLimiter && b.RateLimiter != nil:
		v, inner = b.RateLimiter, b.RateLimiter.BaseFeeMode
	case (b.Mode == MarketCapSchedulerLinear || b.Mode == MarketCapSchedulerExponential) && b.MarketCapScheduler != nil:
		v, inner = b.MarketCapScheduler, b.MarketCapScheduler.BaseFeeMode
	default:
		return cp_amm.BaseFeeParameters{}, fmt.Errorf("%w: mode %d without its fields", ErrInvalidBaseFee, b.Mode)
	}
	if Mode(inner) != b.Mode {
		return cp_amm.BaseFeeParameters{}, fmt.Errorf("%w: field mode %d, Mode %d", ErrInvalidBaseFee, inner, b.Mode)
	}
	raw, err := bin.MarshalBorsh(v)
	if err != nil {
		return cp_amm.BaseFeeParameters{}, err
	}
	var p cp_amm.BaseFeeParameters
	if len(raw) != len(p.Data) {
		return cp_amm.BaseFeeParameters{}, fmt.Errorf("%w: encoded %d bytes, want %d", ErrInvalidBaseFee, len(raw), len(p.Data))
	}
	copy(p.Data[:], raw)
	return p, nil
}
