package client

import (
	"context"
	"fmt"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// CreateCustomPoolParams is the input to CreateCustomPool. The setting fields are the
// program's InitializeCustomizablePoolParameters, with the base fee given decoded.
type CreateCustomPoolParams struct {
	// TokenAMint and TokenBMint are the pool's two mints. Prices are B per A.
	TokenAMint solana.PublicKey
	TokenBMint solana.PublicKey
	// PositionNftMint is the address of a new keypair for the first position's NFT; it must sign.
	PositionNftMint solana.PublicKey
	// Creator becomes the pool creator and receives the first position's NFT. It need not sign.
	Creator solana.PublicKey
	// Payer signs, pays rent, and pays the initial tokens from its own token accounts,
	// which must hold at least 1 unit of each mint. Wrapped SOL is not wrapped for it.
	Payer solana.PublicKey

	// BaseFee is the base fee and its mode. New pools cannot use basefee.RateLimiter.
	BaseFee basefee.BaseFee
	// CompoundingFeeBps is the share of the fee kept in a Compounding pool, else 0.
	CompoundingFeeBps uint16
	// DynamicFee turns on the dynamic fee, or nil for none.
	DynamicFee *cp_amm.DynamicFeeParameters
	// SqrtMinPrice, SqrtMaxPrice and SqrtPrice are Q64.64 sqrt prices; min and max are
	// ignored by Compounding pools.
	SqrtMinPrice bin.Uint128
	SqrtMaxPrice bin.Uint128
	SqrtPrice    bin.Uint128
	// Liquidity is the first position's liquidity; the program derives the token amounts from it.
	Liquidity bin.Uint128
	// HasAlphaVault reserves pre-activation swaps for the alpha vault.
	HasAlphaVault bool
	// ActivationType is 0 for slot, 1 for timestamp.
	ActivationType uint8
	// CollectFeeMode is 0 BothToken, 1 OnlyB, 2 Compounding.
	CollectFeeMode uint8
	// ActivationPoint is the slot or timestamp trading starts, or nil for now.
	ActivationPoint *uint64
}

// CreateCustomPool returns the instructions that create the payer's token accounts if
// missing, then a customizable pool with its first position. It reads both mints.
func (c *DammClient) CreateCustomPool(ctx context.Context, p CreateCustomPoolParams) ([]solana.Instruction, error) {
	baseFee, err := p.BaseFee.Parameters()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidParams, err)
	}
	programs, err := c.tokenPrograms(ctx, p.TokenAMint, p.TokenBMint)
	if err != nil {
		return nil, err
	}
	programA, programB := programs[0], programs[1]
	createA, payerA, err := createATA(p.Payer, p.Payer, p.TokenAMint, programA)
	if err != nil {
		return nil, err
	}
	createB, payerB, err := createATA(p.Payer, p.Payer, p.TokenBMint, programB)
	if err != nil {
		return nil, err
	}
	pool, err := CustomizablePoolAddress(p.TokenAMint, p.TokenBMint)
	if err != nil {
		return nil, err
	}
	position, nftAccount, err := PositionAddresses(p.PositionNftMint)
	if err != nil {
		return nil, err
	}
	vaultA, _, err := cp_amm.FindTokenAVaultPDA(p.TokenAMint, pool)
	if err != nil {
		return nil, fmt.Errorf("damm client: derive vault: %w", err)
	}
	vaultB, _, err := cp_amm.FindTokenBVaultPDA(p.TokenBMint, pool)
	if err != nil {
		return nil, fmt.Errorf("damm client: derive vault: %w", err)
	}
	badgeA, _, err := cp_amm.FindTokenBadgePDA(p.TokenAMint)
	if err != nil {
		return nil, fmt.Errorf("damm client: derive token badge: %w", err)
	}
	badgeB, _, err := cp_amm.FindTokenBadgePDA(p.TokenBMint)
	if err != nil {
		return nil, fmt.Errorf("damm client: derive token badge: %w", err)
	}

	b := cp_amm.NewInitializeCustomizablePoolInstructionBuilder().
		SetCreatorAccount(p.Creator).
		SetPositionNftMintAccount(p.PositionNftMint).
		SetPositionNftAccountAccount(nftAccount).
		SetPayerAccount(p.Payer).
		SetPoolAuthorityAccount(poolAuthority).
		SetPoolAccount(pool).
		SetPositionAccount(position).
		SetTokenAMintAccount(p.TokenAMint).
		SetTokenBMintAccount(p.TokenBMint).
		SetTokenAVaultAccount(vaultA).
		SetTokenBVaultAccount(vaultB).
		SetPayerTokenAAccount(payerA).
		SetPayerTokenBAccount(payerB).
		SetTokenAProgramAccount(programA).
		SetTokenBProgramAccount(programB).
		SetToken2022ProgramAccount(solana.Token2022ProgramID).
		SetSystemProgramAccount(solana.SystemProgramID).
		SetEventAuthorityAccount(eventAuthority).
		SetProgramAccount(cp_amm.ProgramID)
	// Read only for a mint that needs a badge (utils/token.rs validate_mint); the TypeScript SDK passes both always.
	b.AccountMetaSlice = append(b.AccountMetaSlice, solana.Meta(badgeA), solana.Meta(badgeB))
	built, err := b.ValidateAndBuild()
	if err != nil {
		return nil, fmt.Errorf("damm client: build initialize_customizable_pool: %w", err)
	}
	// The generated encoder drops the option byte of option fields inside structs, so encode the data here.
	data, err := encodeInitializeCustomizablePool(initializeCustomizablePoolWire{
		PoolFees: poolFeeParametersWire{
			BaseFee:           baseFee,
			CompoundingFeeBps: p.CompoundingFeeBps,
			DynamicFee:        p.DynamicFee,
		},
		SqrtMinPrice:    p.SqrtMinPrice,
		SqrtMaxPrice:    p.SqrtMaxPrice,
		HasAlphaVault:   p.HasAlphaVault,
		Liquidity:       p.Liquidity,
		SqrtPrice:       p.SqrtPrice,
		ActivationType:  p.ActivationType,
		CollectFeeMode:  p.CollectFeeMode,
		ActivationPoint: p.ActivationPoint,
	})
	if err != nil {
		return nil, err
	}
	init := solana.NewInstruction(cp_amm.ProgramID, built.Accounts(), data)
	return []solana.Instruction{createA, createB, init}, nil
}

// The wire types below copy the generated ones and add the bin:"optional" tag that
// @codama/renderers-go 2.1.0 leaves off option fields inside structs. Without it a nil
// option is written as a zero value and a set one has no Some byte. A test checks the
// copies keep the generated field lists.

type poolFeeParametersWire struct {
	BaseFee           cp_amm.BaseFeeParameters
	CompoundingFeeBps uint16
	Padding           uint8
	DynamicFee        *cp_amm.DynamicFeeParameters `bin:"optional"`
}

type initializeCustomizablePoolWire struct {
	PoolFees        poolFeeParametersWire
	SqrtMinPrice    bin.Uint128
	SqrtMaxPrice    bin.Uint128
	HasAlphaVault   bool
	Liquidity       bin.Uint128
	SqrtPrice       bin.Uint128
	ActivationType  uint8
	CollectFeeMode  uint8
	ActivationPoint *uint64 `bin:"optional"`
}

// encodeInitializeCustomizablePool returns the instruction data: discriminator, then Borsh args.
func encodeInitializeCustomizablePool(args initializeCustomizablePoolWire) ([]byte, error) {
	body, err := bin.MarshalBorsh(args)
	if err != nil {
		return nil, fmt.Errorf("damm client: encode initialize_customizable_pool args: %w", err)
	}
	return append(append([]byte{}, cp_amm.InitializeCustomizablePoolDiscriminator...), body...), nil
}
