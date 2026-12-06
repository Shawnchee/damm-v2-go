package client

import (
	"context"
	"fmt"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// CreatePositionParams is the input to CreatePosition.
type CreatePositionParams struct {
	// Pool is the pool the position belongs to.
	Pool solana.PublicKey
	// PositionNftMint is the address of a new keypair for the position's NFT; it must sign.
	PositionNftMint solana.PublicKey
	// Owner receives the position NFT. It need not sign.
	Owner solana.PublicKey
	// Payer pays rent and signs.
	Payer solana.PublicKey
}

// CreatePosition returns the instruction that creates an empty position and its NFT. It
// makes no RPC call, so it can share a transaction with CreateCustomPool or AddLiquidity.
func (c *DammClient) CreatePosition(_ context.Context, p CreatePositionParams) ([]solana.Instruction, error) {
	position, nftAccount, err := PositionAddresses(p.PositionNftMint)
	if err != nil {
		return nil, err
	}
	ix, err := cp_amm.NewCreatePositionInstructionBuilder().
		SetOwnerAccount(p.Owner).
		SetPositionNftMintAccount(p.PositionNftMint).
		SetPositionNftAccountAccount(nftAccount).
		SetPoolAccount(p.Pool).
		SetPositionAccount(position).
		SetPoolAuthorityAccount(poolAuthority).
		SetPayerAccount(p.Payer).
		SetTokenProgramAccount(solana.Token2022ProgramID).
		SetSystemProgramAccount(solana.SystemProgramID).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID).
		ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build create_position: %w", err)
	}
	return []solana.Instruction{ix}, nil
}

// AddLiquidityParams is the input to AddLiquidity.
type AddLiquidityParams struct {
	// Pool is the position's pool.
	Pool solana.PublicKey
	// PositionNftMint is the position's NFT mint.
	PositionNftMint solana.PublicKey
	// PositionNftAccount holds the position NFT, or nil for the account CreatePosition made.
	PositionNftAccount *solana.PublicKey
	// Owner holds the position NFT, signs, pays for token account creation, and pays the
	// tokens from its token accounts. Wrapped SOL is not wrapped for it.
	Owner solana.PublicKey
	// LiquidityDelta is the liquidity to add. The program rounds the token amounts up.
	LiquidityDelta bin.Uint128
	// MaxAmountA and MaxAmountB are the most of each token the program may take.
	MaxAmountA uint64
	MaxAmountB uint64
}

// AddLiquidity returns the instructions that create the owner's token accounts if missing,
// then add liquidity to a position. It reads the pool and both mints but not the position,
// so it can follow CreatePosition in the same transaction.
func (c *DammClient) AddLiquidity(ctx context.Context, p AddLiquidityParams) ([]solana.Instruction, error) {
	a, err := c.positionAccounts(ctx, p.Pool, p.PositionNftMint, p.PositionNftAccount, p.Owner)
	if err != nil {
		return nil, err
	}
	ix, err := cp_amm.NewAddLiquidityInstructionBuilder().
		SetParams(cp_amm.AddLiquidityParameters{
			LiquidityDelta:        p.LiquidityDelta,
			TokenAAmountThreshold: p.MaxAmountA,
			TokenBAmountThreshold: p.MaxAmountB,
		}).
		SetPoolAccount(p.Pool).
		SetPositionAccount(a.position).
		SetTokenAAccountAccount(a.ataA).
		SetTokenBAccountAccount(a.ataB).
		SetTokenAVaultAccount(a.pool.TokenAVault).
		SetTokenBVaultAccount(a.pool.TokenBVault).
		SetTokenAMintAccount(a.pool.TokenAMint).
		SetTokenBMintAccount(a.pool.TokenBMint).
		SetPositionNftAccountAccount(a.nftAccount).
		SetSignerAccount(p.Owner).
		SetTokenAProgramAccount(a.programA).
		SetTokenBProgramAccount(a.programB).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID).
		ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build add_liquidity: %w", err)
	}
	return append(a.createATAs, ix), nil
}

// RemoveLiquidityParams is the input to RemoveLiquidity.
type RemoveLiquidityParams struct {
	// Pool is the position's pool.
	Pool solana.PublicKey
	// PositionNftMint is the position's NFT mint.
	PositionNftMint solana.PublicKey
	// PositionNftAccount holds the position NFT, or nil for the account CreatePosition made.
	PositionNftAccount *solana.PublicKey
	// Owner holds the position NFT, signs, pays for token account creation, and receives the tokens.
	Owner solana.PublicKey
	// LiquidityDelta is the liquidity to remove, at most the position's unlocked liquidity.
	// The program rounds the token amounts down.
	LiquidityDelta bin.Uint128
	// MinAmountA and MinAmountB are the least of each token the owner accepts.
	MinAmountA uint64
	MinAmountB uint64
}

// RemoveLiquidity returns the instructions that create the owner's token accounts if
// missing, then remove part of a position's unlocked liquidity. It reads the pool and both mints.
func (c *DammClient) RemoveLiquidity(ctx context.Context, p RemoveLiquidityParams) ([]solana.Instruction, error) {
	a, err := c.positionAccounts(ctx, p.Pool, p.PositionNftMint, p.PositionNftAccount, p.Owner)
	if err != nil {
		return nil, err
	}
	ix, err := cp_amm.NewRemoveLiquidityInstructionBuilder().
		SetParams(cp_amm.RemoveLiquidityParameters{
			LiquidityDelta:        p.LiquidityDelta,
			TokenAAmountThreshold: p.MinAmountA,
			TokenBAmountThreshold: p.MinAmountB,
		}).
		SetPoolAuthorityAccount(poolAuthority).
		SetPoolAccount(p.Pool).
		SetPositionAccount(a.position).
		SetTokenAAccountAccount(a.ataA).
		SetTokenBAccountAccount(a.ataB).
		SetTokenAVaultAccount(a.pool.TokenAVault).
		SetTokenBVaultAccount(a.pool.TokenBVault).
		SetTokenAMintAccount(a.pool.TokenAMint).
		SetTokenBMintAccount(a.pool.TokenBMint).
		SetPositionNftAccountAccount(a.nftAccount).
		SetSignerAccount(p.Owner).
		SetTokenAProgramAccount(a.programA).
		SetTokenBProgramAccount(a.programB).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID).
		ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build remove_liquidity: %w", err)
	}
	return append(a.createATAs, ix), nil
}

// ClaimPositionFeeParams is the input to ClaimPositionFee.
type ClaimPositionFeeParams struct {
	// Pool is the position's pool.
	Pool solana.PublicKey
	// PositionNftMint is the position's NFT mint.
	PositionNftMint solana.PublicKey
	// PositionNftAccount holds the position NFT, or nil for the account CreatePosition made.
	PositionNftAccount *solana.PublicKey
	// Owner holds the position NFT, signs, and receives the fees in its associated token
	// accounts, which must already exist: this method returns one instruction, so it cannot create them.
	Owner solana.PublicKey
}

// ClaimPositionFee returns the instruction that sends a position's unclaimed fees to the
// owner's token accounts. It reads the pool and both mints.
func (c *DammClient) ClaimPositionFee(ctx context.Context, p ClaimPositionFeeParams) (solana.Instruction, error) {
	a, err := c.positionAccounts(ctx, p.Pool, p.PositionNftMint, p.PositionNftAccount, p.Owner)
	if err != nil {
		return nil, err
	}
	ix, err := cp_amm.NewClaimPositionFeeInstructionBuilder().
		SetPoolAuthorityAccount(poolAuthority).
		SetPoolAccount(p.Pool).
		SetPositionAccount(a.position).
		SetTokenAAccountAccount(a.ataA).
		SetTokenBAccountAccount(a.ataB).
		SetTokenAVaultAccount(a.pool.TokenAVault).
		SetTokenBVaultAccount(a.pool.TokenBVault).
		SetTokenAMintAccount(a.pool.TokenAMint).
		SetTokenBMintAccount(a.pool.TokenBMint).
		SetPositionNftAccountAccount(a.nftAccount).
		SetSignerAccount(p.Owner).
		SetTokenAProgramAccount(a.programA).
		SetTokenBProgramAccount(a.programB).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID).
		ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build claim_position_fee: %w", err)
	}
	return ix, nil
}

// positionAccounts is poolTokens plus a position's addresses.
type positionAccounts struct {
	*poolTokens
	position, nftAccount solana.PublicKey
}

// positionAccounts reads the pool and its mints and derives the position's accounts.
// nftAccount overrides the derived NFT account when set.
func (c *DammClient) positionAccounts(ctx context.Context, pool, nftMint solana.PublicKey, nftAccount *solana.PublicKey, owner solana.PublicKey) (*positionAccounts, error) {
	position, derived, err := PositionAddresses(nftMint)
	if err != nil {
		return nil, err
	}
	if nftAccount != nil {
		derived = *nftAccount
	}
	t, err := c.readPoolTokens(ctx, pool, owner, owner)
	if err != nil {
		return nil, err
	}
	return &positionAccounts{poolTokens: t, position: position, nftAccount: derived}, nil
}
