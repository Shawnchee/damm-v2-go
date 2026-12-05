// Package client builds DAMM v2 instructions and reads DAMM v2 accounts. Each method finds
// the accounts its instruction needs (PDAs, token accounts, token programs, position NFT
// accounts) and returns instructions, not transactions: the caller sets the blockhash,
// signs and sends.
package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	associatedtokenaccount "github.com/gagliardetto/solana-go/programs/associated-token-account"
	"github.com/gagliardetto/solana-go/rpc"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/helpers"
)

// ErrInvalidParams means a parameter is out of range.
var ErrInvalidParams = errors.New("damm client: invalid parameters")

// commitment is used for every read, so a read sees transactions the caller just confirmed.
const commitment = rpc.CommitmentConfirmed

// DammClient reads DAMM v2 accounts and builds DAMM v2 instructions over one RPC endpoint.
type DammClient struct {
	rpc *rpc.Client
}

// NewDammClient returns a client for the JSON-RPC endpoint at rpcURL (http or https).
func NewDammClient(rpcURL string) (*DammClient, error) {
	u, err := url.Parse(rpcURL)
	if err != nil {
		return nil, fmt.Errorf("damm client: parse rpc url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("damm client: rpc url %q must be http(s)://host", rpcURL)
	}
	return &DammClient{rpc: rpc.New(rpcURL)}, nil
}

// GetPool reads and decodes a Pool account.
func (c *DammClient) GetPool(ctx context.Context, pool solana.PublicKey) (*cp_amm.Pool, error) {
	var out cp_amm.Pool
	if err := c.readAccount(ctx, pool, &out); err != nil {
		return nil, fmt.Errorf("damm client: pool %s: %w", pool, err)
	}
	return &out, nil
}

// GetPosition reads and decodes a Position account.
func (c *DammClient) GetPosition(ctx context.Context, position solana.PublicKey) (*cp_amm.Position, error) {
	var out cp_amm.Position
	if err := c.readAccount(ctx, position, &out); err != nil {
		return nil, fmt.Errorf("damm client: position %s: %w", position, err)
	}
	return &out, nil
}

// readAccount fetches a DAMM-owned account and Borsh-decodes it into out, which checks the discriminator.
func (c *DammClient) readAccount(ctx context.Context, address solana.PublicKey, out any) error {
	acc, err := c.rpc.GetAccountInfoWithOpts(ctx, address, &rpc.GetAccountInfoOpts{Commitment: commitment})
	if err != nil {
		return err
	}
	return decodeOwned(acc.Value, out)
}

// decodeOwned checks acc is owned by the DAMM v2 program and decodes it into out.
func decodeOwned(acc *rpc.Account, out any) error {
	if !acc.Owner.Equals(cp_amm.ProgramID) {
		return fmt.Errorf("owned by %s, not the DAMM v2 program", acc.Owner)
	}
	return bin.NewBorshDecoder(acc.Data.GetBinary()).Decode(out)
}

// tokenPrograms returns the token program that owns each mint: SPL Token or Token-2022.
func (c *DammClient) tokenPrograms(ctx context.Context, mints ...solana.PublicKey) ([]solana.PublicKey, error) {
	res, err := c.rpc.GetMultipleAccountsWithOpts(ctx, mints, &rpc.GetMultipleAccountsOpts{Commitment: commitment})
	if err != nil {
		return nil, fmt.Errorf("damm client: read mints: %w", err)
	}
	if len(res.Value) != len(mints) {
		return nil, fmt.Errorf("damm client: read mints: got %d accounts for %d mints", len(res.Value), len(mints))
	}
	out := make([]solana.PublicKey, len(mints))
	for i, acc := range res.Value {
		if acc == nil {
			return nil, fmt.Errorf("damm client: mint %s not found", mints[i])
		}
		if !acc.Owner.Equals(solana.TokenProgramID) && !acc.Owner.Equals(solana.Token2022ProgramID) {
			return nil, fmt.Errorf("damm client: mint %s is owned by %s, not a token program", mints[i], acc.Owner)
		}
		out[i] = acc.Owner
	}
	return out, nil
}

// poolTokens is a pool with the token program of each mint and an owner's token accounts.
type poolTokens struct {
	pool               *cp_amm.Pool
	programA, programB solana.PublicKey
	ataA, ataB         solana.PublicKey
	createATAs         []solana.Instruction
}

// readPoolTokens reads a pool and its mints, and prepares owner's token accounts for both
// mints, created if missing with payer paying.
func (c *DammClient) readPoolTokens(ctx context.Context, poolAddress, owner, payer solana.PublicKey) (*poolTokens, error) {
	pool, err := c.GetPool(ctx, poolAddress)
	if err != nil {
		return nil, err
	}
	programs, err := c.tokenPrograms(ctx, pool.TokenAMint, pool.TokenBMint)
	if err != nil {
		return nil, err
	}
	t := &poolTokens{pool: pool, programA: programs[0], programB: programs[1]}
	createA, ataA, err := createATA(payer, owner, pool.TokenAMint, t.programA)
	if err != nil {
		return nil, err
	}
	createB, ataB, err := createATA(payer, owner, pool.TokenBMint, t.programB)
	if err != nil {
		return nil, err
	}
	t.ataA, t.ataB = ataA, ataB
	t.createATAs = []solana.Instruction{createA, createB}
	return t, nil
}

// createATA creates owner's associated token account for mint if it does not exist yet.
func createATA(payer, owner, mint, tokenProgram solana.PublicKey) (solana.Instruction, solana.PublicKey, error) {
	ata, _, err := solana.FindAssociatedTokenAddressWithProgram(owner, mint, tokenProgram)
	if err != nil {
		return nil, solana.PublicKey{}, fmt.Errorf("damm client: derive token account: %w", err)
	}
	ix := associatedtokenaccount.NewCreateIdempotentInstructionBuilder().
		SetPayer(payer).SetWallet(owner).SetMint(mint).SetTokenProgram(tokenProgram).Build()
	return ix, ata, nil
}

// PositionAddresses returns the position account and the position NFT account for a position NFT mint.
func PositionAddresses(positionNftMint solana.PublicKey) (position, nftAccount solana.PublicKey, err error) {
	if position, _, err = cp_amm.FindPositionPDA(positionNftMint); err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("damm client: derive position: %w", err)
	}
	if nftAccount, _, err = cp_amm.FindPositionNftAccountPDA(positionNftMint); err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("damm client: derive position nft account: %w", err)
	}
	return position, nftAccount, nil
}

// CustomizablePoolAddress returns the address of the customizable pool for two mints, in
// either order: ["cpool", larger mint, smaller mint] (ix_initialize_customizable_pool.rs).
func CustomizablePoolAddress(mintA, mintB solana.PublicKey) (solana.PublicKey, error) {
	hi, lo := mintA, mintB
	if bytes.Compare(hi[:], lo[:]) < 0 {
		hi, lo = lo, hi
	}
	addr, _, err := solana.FindProgramAddress([][]byte{[]byte("cpool"), hi[:], lo[:]}, cp_amm.ProgramID)
	if err != nil {
		return solana.PublicKey{}, fmt.Errorf("damm client: derive pool: %w", err)
	}
	return addr, nil
}

// eventAuthority and poolAuthority are fixed PDAs of the DAMM v2 program.
var (
	eventAuthority = helpers.DeriveEventAuthorityPDA()
	poolAuthority  = helpers.DerivePoolAuthorityPDA()
)
