// Package quote computes DAMM v2 swap quotes offline, with the program's integer math and rounding.
//
// It ports the swap path of the cp-amm program (instructions/swap/ix_p_swap.rs and
// state/pool.rs) at release 0.2.5, which mainnet runs. A quote needs no RPC call: the
// caller passes the pool and the current slot and timestamp. Anything the quote cannot
// reproduce exactly returns an error instead of an amount.
package quote

import (
	"fmt"
	"math/big"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// SwapMode selects how the amount is read. Values match the program's swap2 swap_mode.
type SwapMode uint8

const (
	// ExactIn spends exactly Amount of the input token, or fails.
	ExactIn SwapMode = 0
	// PartialFill spends up to Amount, stopping where the pool's price range ends.
	PartialFill SwapMode = 1
	// ExactOut receives exactly Amount of the output token, or fails.
	ExactOut SwapMode = 2
)

// TransferFee is a Token-2022 mint's transfer fee for the current epoch.
type TransferFee struct {
	// BasisPoints is the fee rate, in 1/10000 of the amount.
	BasisPoints uint16
	// MaximumFee caps the fee per transfer, in token units.
	MaximumFee uint64
}

// isZero matches Token-2022: either field zero means no fee is charged.
func (f *TransferFee) isZero() bool {
	return f == nil || f.BasisPoints == 0 || f.MaximumFee == 0
}

// GetQuoteParams is the input to GetQuote.
type GetQuoteParams struct {
	// Pool is the pool account, as decoded by the generated client.
	Pool *cp_amm.Pool
	// AToB is true to swap token A for token B, false for B to A.
	AToB bool
	// SwapMode selects exact-in, partial fill or exact-out.
	SwapMode SwapMode
	// Amount is the input for ExactIn and PartialFill, and the output for ExactOut.
	Amount uint64
	// SlippageBps widens MinimumAmountOut or MaximumAmountIn, from 0 to 10_000.
	SlippageBps uint16
	// HasReferral is true when the swap passes a referral token account.
	HasReferral bool
	// CurrentSlot and CurrentTimestamp are the chain clock the swap will see. Set both:
	// the pool's activation type picks one for fees and activation. The timestamp also
	// moves the dynamic fee references, which only the program's post-swap checks read.
	CurrentSlot      uint64
	CurrentTimestamp uint64
	// TokenATransferFee and TokenBTransferFee are the mints' current-epoch transfer fees.
	// Required for a Token-2022 mint (pass a zero TransferFee if it has none); nil for SPL Token.
	// A non-zero fee is not supported.
	TokenATransferFee *TransferFee
	TokenBTransferFee *TransferFee
}

// QuoteResult is what the program would do with the swap.
type QuoteResult struct {
	// AmountIn is what the user pays, fees included. For a partial fill it is the part the pool takes.
	AmountIn uint64
	// AmountOut is what the user receives, fees excluded.
	AmountOut uint64
	// MinimumAmountOut is AmountOut less slippage (ExactIn, PartialFill), or AmountOut (ExactOut).
	MinimumAmountOut uint64
	// MaximumAmountIn is AmountIn plus slippage (ExactOut), or AmountIn (ExactIn, PartialFill).
	MaximumAmountIn uint64
	// TotalFee is ClaimingFee + CompoundingFee + ProtocolFee + ReferralFee. Fees are in the
	// output token, except B to A in OnlyB and Compounding pools, where they are in token B.
	TotalFee uint64
	// ClaimingFee goes to liquidity providers, CompoundingFee stays in a compounding pool,
	// ProtocolFee goes to the protocol and ReferralFee to the referral account.
	ClaimingFee    uint64
	CompoundingFee uint64
	ProtocolFee    uint64
	ReferralFee    uint64
	// NextSqrtPrice is the pool's sqrt price after the swap, in Q64.64.
	NextSqrtPrice *big.Int
	// RateLimited is true when the pool's rate limiter prices this swap. The program then
	// requires the instructions sysvar as the first remaining account and no other swap
	// on this pool in the transaction.
	RateLimited bool
}

// activationType values (utils/activation_handler.rs ActivationType).
const (
	activationSlot      = 0
	activationTimestamp = 1
)

// tokenFlagToken2022 marks a Token-2022 mint (utils/token.rs TokenProgramFlags).
const tokenFlagToken2022 = 1

// GetQuote returns the result the program would produce for the swap.
func GetQuote(p GetQuoteParams) (QuoteResult, error) {
	r, err := quoteSwap(p)
	if err != nil {
		return QuoteResult{}, err
	}
	return withSlippage(r, p.SwapMode, p.SlippageBps)
}

// quoteSwap checks the input in the order of ix_p_swap.rs, then runs one swap mode
// (swap_exact_in.rs, swap_partial_fill.rs, swap_exact_out.rs) and the pool update.
// One difference: the base fee is decoded up front, so a pool with an unknown fee mode
// always returns ErrInvalidPool, where the program may hit a curve error first.
func quoteSwap(p GetQuoteParams) (swapResult, error) {
	if err := checkParams(p); err != nil {
		return swapResult{}, err
	}
	pool := p.Pool
	var currentPoint uint64
	switch pool.ActivationType {
	case activationSlot:
		currentPoint = p.CurrentSlot
	case activationTimestamp:
		currentPoint = p.CurrentTimestamp
	default:
		return swapResult{}, fmt.Errorf("%w: activation type %d", ErrInvalidPool, pool.ActivationType)
	}
	// Our scope: the whitelisted vault may swap shortly before activation; this quote does not.
	if pool.PoolStatus != 0 || currentPoint < pool.ActivationPoint {
		return swapResult{}, ErrPoolDisabled
	}

	s := &swapState{pool: pool, currentPoint: currentPoint, reserveA: pool.TokenAAmount, reserveB: pool.TokenBAmount}
	if pool.CollectFeeMode == collectFeeCompounding {
		s.curve = compounding{a: pool.TokenAAmount, b: pool.TokenBAmount}
	} else if pool.CollectFeeMode <= collectFeeOnlyB {
		s.curve = concentrated{
			sqrtMin: bigU128(pool.SqrtMinPrice), sqrtMax: bigU128(pool.SqrtMaxPrice),
			sqrtPrice: bigU128(pool.SqrtPrice), liquidity: bigU128(pool.Liquidity),
		}
	} else {
		return swapResult{}, fmt.Errorf("%w: collect fee mode %d", ErrInvalidPool, pool.CollectFeeMode)
	}
	// Layout V0 pools did not track reserves; the program fills them in before the swap.
	if pool.LayoutVersion == 0 {
		var err error
		if s.reserveA, s.reserveB, err = s.curve.reserves(pool.TokenAAmount, pool.TokenBAmount); err != nil {
			return swapResult{}, err
		}
	} else if pool.LayoutVersion != 1 {
		return swapResult{}, fmt.Errorf("%w: layout version %d", ErrInvalidPool, pool.LayoutVersion)
	}
	if p.Amount == 0 {
		return swapResult{}, ErrAmountIsZero
	}
	if err := s.updateReferences(p.CurrentTimestamp); err != nil {
		return swapResult{}, err
	}

	s.dir = bToA
	if p.AToB {
		s.dir = aToB
	}
	var err error
	if s.mode, err = getFeeMode(pool.CollectFeeMode, s.dir, p.HasReferral); err != nil {
		return swapResult{}, err
	}
	if s.maxFee, err = maxFeeNumerator(pool.FeeVersion); err != nil {
		return swapResult{}, fmt.Errorf("%w: fee version %d", err, pool.FeeVersion)
	}
	bf, err := basefee.DecodePool(pool.PoolFees.BaseFee.BaseFeeInfo)
	if err != nil {
		return swapResult{}, fmt.Errorf("%w: %w", ErrInvalidPool, err)
	}
	if s.baseFee, err = newBaseFeeHandler(bf); err != nil {
		return swapResult{}, err
	}
	rl, isLimiter := s.baseFee.(rateLimiter)
	rateLimited := isLimiter && rl.isApplied(s)

	var r swapResult
	switch p.SwapMode {
	case ExactIn:
		r, err = s.exactIn(p.Amount)
	case PartialFill:
		if r, err = s.partialFill(p.Amount); err == nil && r.includedFeeInputAmount == 0 {
			err = ErrAmountIsZero
		}
	default:
		r, err = s.exactOut(p.Amount)
	}
	if err != nil {
		return swapResult{}, err
	}
	if err := s.apply(&r); err != nil {
		return swapResult{}, err
	}
	r.rateLimited = rateLimited
	return r, nil
}

func checkParams(p GetQuoteParams) error {
	if p.Pool == nil {
		return fmt.Errorf("%w: pool is required", ErrInvalidParams)
	}
	if p.SwapMode > ExactOut {
		return fmt.Errorf("%w: swap mode %d", ErrInvalidParams, p.SwapMode)
	}
	// Our bound: above 10_000 bps the minimum out would be negative.
	if p.SlippageBps > maxBasisPoint {
		return fmt.Errorf("%w: slippage %d bps is over 10000", ErrInvalidParams, p.SlippageBps)
	}
	// Our check: a Token-2022 mint may carry a transfer fee, so nil there is a caller mistake.
	if p.Pool.TokenAFlag == tokenFlagToken2022 && p.TokenATransferFee == nil {
		return fmt.Errorf("%w: token A is a Token-2022 mint; pass its transfer fee (zero if none)", ErrInvalidParams)
	}
	if p.Pool.TokenBFlag == tokenFlagToken2022 && p.TokenBTransferFee == nil {
		return fmt.Errorf("%w: token B is a Token-2022 mint; pass its transfer fee (zero if none)", ErrInvalidParams)
	}
	if !p.TokenATransferFee.isZero() || !p.TokenBTransferFee.isZero() {
		return fmt.Errorf("%w: mint with a transfer fee", ErrUnsupported)
	}
	return nil
}

// withSlippage adds the slippage bounds. Both round down, as in the TypeScript SDK
// (helpers/utils.ts getAmountWithSlippage).
func withSlippage(r swapResult, mode SwapMode, bps uint16) (QuoteResult, error) {
	out := QuoteResult{
		AmountIn:         r.includedFeeInputAmount,
		AmountOut:        r.outputAmount,
		MinimumAmountOut: r.outputAmount,
		MaximumAmountIn:  r.includedFeeInputAmount,
		ClaimingFee:      r.fees.claiming,
		CompoundingFee:   r.fees.compounding,
		ProtocolFee:      r.fees.protocol,
		ReferralFee:      r.fees.referral,
		NextSqrtPrice:    r.nextSqrtPrice,
		RateLimited:      r.rateLimited,
	}
	var err error
	for _, f := range []uint64{r.fees.claiming, r.fees.compounding, r.fees.protocol, r.fees.referral} {
		if out.TotalFee, err = addU64(out.TotalFee, f); err != nil {
			return QuoteResult{}, err
		}
	}
	// Our choice: a bound past u64 is an error, not clamped to the u64 maximum.
	if mode == ExactOut {
		out.MaximumAmountIn, err = mulDivU64(r.includedFeeInputAmount, maxBasisPoint+uint64(bps), maxBasisPoint, roundDown)
	} else {
		out.MinimumAmountOut, err = mulDivU64(r.outputAmount, maxBasisPoint-uint64(bps), maxBasisPoint, roundDown)
	}
	if err != nil {
		return QuoteResult{}, err
	}
	return out, nil
}
