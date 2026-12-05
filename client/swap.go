package client

import (
	"context"
	"fmt"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/programs/token"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

// GetQuoteParams is the input to GetQuote.
type GetQuoteParams = quote.GetQuoteParams

// QuoteResult is what the program would do with the swap.
type QuoteResult = quote.QuoteResult

// GetQuote returns the swap's result with the program's math. It makes no RPC call.
func (c *DammClient) GetQuote(p GetQuoteParams) (QuoteResult, error) {
	return quote.GetQuote(p)
}

// SwapParams is the input to Swap.
type SwapParams struct {
	// Pool is the pool to swap on.
	Pool solana.PublicKey
	// Owner signs, pays for token account creation, and owns the input and output token accounts.
	Owner solana.PublicKey
	// AToB is true to swap token A for token B, false for B to A.
	AToB bool
	// SwapMode selects exact-in, partial fill or exact-out.
	SwapMode quote.SwapMode
	// Amount is the input for ExactIn and PartialFill, and the output for ExactOut.
	Amount uint64
	// Limit is the minimum output for ExactIn and PartialFill, and the maximum input for
	// ExactOut. Pass the quote's MinimumAmountOut or MaximumAmountIn.
	Limit uint64
	// RateLimited adds the instructions sysvar the program needs inside a rate limiter
	// window. Pass the quote's RateLimited.
	RateLimited bool
	// ReferralTokenAccount receives the referral fee, or nil for no referral. It holds the
	// fee token: the output token, or token B for B to A in OnlyB and Compounding pools.
	ReferralTokenAccount *solana.PublicKey
}

// Swap returns the instructions for a swap2: create the owner's token accounts if missing,
// wrap SOL when the input is wrapped SOL, then swap. It reads the pool and both mints.
// Wrapped SOL received or left over stays wrapped.
func (c *DammClient) Swap(ctx context.Context, p SwapParams) ([]solana.Instruction, error) {
	if p.SwapMode > quote.ExactOut {
		return nil, fmt.Errorf("%w: swap mode %d", ErrInvalidParams, p.SwapMode)
	}
	t, err := c.readPoolTokens(ctx, p.Pool, p.Owner, p.Owner)
	if err != nil {
		return nil, err
	}
	ixs := t.createATAs
	inputMint, inputATA := t.pool.TokenBMint, t.ataB
	if p.AToB {
		inputMint, inputATA = t.pool.TokenAMint, t.ataA
	}
	if inputMint.Equals(solana.WrappedSol) {
		// ExactOut spends at most Limit; the other modes spend at most Amount.
		wrap := p.Amount
		if p.SwapMode == quote.ExactOut {
			wrap = p.Limit
		}
		ixs = append(ixs,
			system.NewTransferInstruction(wrap, p.Owner, inputATA).Build(),
			token.NewSyncNativeInstruction(inputATA).Build(),
		)
	}
	swap, err := buildSwap(p, t)
	if err != nil {
		return nil, err
	}
	return append(ixs, swap), nil
}

// buildSwap returns the swap2 instruction for a pool already read.
func buildSwap(p SwapParams, t *poolTokens) (solana.Instruction, error) {
	input, output := t.ataB, t.ataA
	if p.AToB {
		input, output = t.ataA, t.ataB
	}
	b := cp_amm.NewSwap2InstructionBuilder().
		SetParams(cp_amm.SwapParameters2{Amount0: p.Amount, Amount1: p.Limit, SwapMode: uint8(p.SwapMode)}).
		SetPoolAuthorityAccount(poolAuthority).
		SetPoolAccount(p.Pool).
		SetInputTokenAccountAccount(input).
		SetOutputTokenAccountAccount(output).
		SetTokenAVaultAccount(t.pool.TokenAVault).
		SetTokenBVaultAccount(t.pool.TokenBVault).
		SetTokenAMintAccount(t.pool.TokenAMint).
		SetTokenBMintAccount(t.pool.TokenBMint).
		SetPayerAccount(p.Owner).
		SetTokenAProgramAccount(t.programA).
		SetTokenBProgramAccount(t.programB).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID)
	// Left unset, the builder passes the DAMM v2 program ID, which the program reads as no referral.
	if p.ReferralTokenAccount != nil {
		b.SetReferralTokenAccountAccount(*p.ReferralTokenAccount)
	}
	// The program reads it as remaining account 0 only inside the window (ix_p_swap.rs validate_single_swap_instruction).
	if p.RateLimited {
		b.AccountMetaSlice = append(b.AccountMetaSlice, solana.Meta(solana.SysVarInstructionsPubkey))
	}
	ix, err := b.ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build swap2: %w", err)
	}
	return ix, nil
}
