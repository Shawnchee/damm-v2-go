// Command devnet creates a DAMM v2 pool on devnet, opens a position, adds liquidity,
// quotes and swaps, then claims the position fee.
//
//	RPC_URL=https://api.devnet.solana.com KEYPAIR_PATH=~/.config/solana/id.json go run ./examples/devnet
//
// The keypair pays for everything and needs about 0.3 devnet SOL. Each run wraps 0.15 SOL
// and leaves what the pool doesn't use wrapped.
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"math/big"
	"os"
	"time"

	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	associatedtokenaccount "github.com/gagliardetto/solana-go/programs/associated-token-account"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/MeteoraAg/damm-v2-go/basefee"
	"github.com/MeteoraAg/damm-v2-go/client"
	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
	"github.com/MeteoraAg/damm-v2-go/quote"
)

func main() {
	rpcURL, keypairPath := os.Getenv("RPC_URL"), os.Getenv("KEYPAIR_PATH")
	if rpcURL == "" || keypairPath == "" {
		log.Fatal("set RPC_URL and KEYPAIR_PATH")
	}
	payer, err := solana.PrivateKeyFromSolanaKeygenFile(keypairPath)
	if err != nil {
		log.Fatalf("load keypair: %v", err)
	}
	c, err := client.NewDammClient(rpcURL)
	if err != nil {
		log.Fatal(err)
	}
	r := rpc.New(rpcURL)
	ctx := context.Background()
	me := payer.PublicKey()

	// 0. Setup: a new token A, and wrapped SOL as token B. The pool takes both from our accounts.
	mintA := setupTokens(ctx, r, payer)
	fmt.Println("token A:", mintA)

	// 1. Pool: price 1 (raw units), 1% flat fee, fees in both tokens.
	maxSqrtPrice, _ := new(big.Int).SetString("79226673521066979257578248091", 10)
	creatorNft := solana.NewWallet()
	ixs, err := c.CreateCustomPool(ctx, client.CreateCustomPoolParams{
		TokenAMint:      mintA,
		TokenBMint:      solana.WrappedSol,
		PositionNftMint: creatorNft.PublicKey(),
		Creator:         me,
		Payer:           me,
		BaseFee: basefee.BaseFee{ // a time scheduler with no periods is a flat fee
			Mode:          basefee.TimeSchedulerLinear,
			TimeScheduler: &cp_amm.BorshFeeTimeScheduler{CliffFeeNumerator: 10_000_000}, // 1% of 1e9
		},
		SqrtMinPrice:   bin.Uint128{Lo: 4295048016},
		SqrtMaxPrice:   toUint128(maxSqrtPrice),
		SqrtPrice:      bin.Uint128{Hi: 1},           // sqrt(1) in Q64.64
		Liquidity:      bin.Uint128{Hi: 100_000_000}, // about 0.1 SOL and 100 token A
		ActivationType: 0,                            // slot
		CollectFeeMode: 0,                            // BothToken
	})
	if err != nil {
		log.Fatal(err)
	}
	send(ctx, r, "create pool", ixs, payer, creatorNft.PrivateKey)
	pool, err := client.CustomizablePoolAddress(mintA, solana.WrappedSol)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("pool:", pool)

	// 2. A second position, owned by us.
	nft := solana.NewWallet()
	ixs, err = c.CreatePosition(ctx, client.CreatePositionParams{Pool: pool, PositionNftMint: nft.PublicKey(), Owner: me, Payer: me})
	if err != nil {
		log.Fatal(err)
	}
	send(ctx, r, "create position", ixs, payer, nft.PrivateKey)

	// 3. Add liquidity; the program takes at most the maximums.
	ixs, err = c.AddLiquidity(ctx, client.AddLiquidityParams{
		Pool: pool, PositionNftMint: nft.PublicKey(), Owner: me,
		LiquidityDelta: bin.Uint128{Hi: 10_000_000}, MaxAmountA: 20_000_000, MaxAmountB: 20_000_000,
	})
	if err != nil {
		log.Fatal(err)
	}
	send(ctx, r, "add liquidity", ixs, payer)

	// 4. Quote 0.01 SOL for token A (B to A) with 1% slippage. The quote needs the clock, not an RPC call.
	poolState, err := c.GetPool(ctx, pool)
	if err != nil {
		log.Fatal(err)
	}
	slot, err := r.GetSlot(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		log.Fatal(err)
	}
	const amountIn = 10_000_000 // lamports
	q, err := c.GetQuote(client.GetQuoteParams{
		Pool:        poolState,
		AToB:        false,
		SwapMode:    quote.ExactIn,
		Amount:      amountIn,
		SlippageBps: 100,
		CurrentSlot: slot,
		// this pool activates by slot and has a flat fee, so wall time is enough
		CurrentTimestamp: uint64(time.Now().Unix()),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("quote: in %d lamports, out %d token A, min out %d, total fee %d\n",
		q.AmountIn, q.AmountOut, q.MinimumAmountOut, q.TotalFee)

	// 5. Swap with the quote's minimum as the limit.
	ixs, err = c.Swap(ctx, client.SwapParams{
		Pool: pool, Owner: me, AToB: false, SwapMode: quote.ExactIn,
		Amount: amountIn, Limit: q.MinimumAmountOut, RateLimited: q.RateLimited,
	})
	if err != nil {
		log.Fatal(err)
	}
	send(ctx, r, "swap", ixs, payer)

	// 6. Claim our position's share of the swap fee.
	position, _, err := client.PositionAddresses(nft.PublicKey())
	if err != nil {
		log.Fatal(err)
	}
	fee, err := c.GetUnclaimFee(ctx, position)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("unclaimed fee: %d token A, %d lamports\n", fee.FeeA, fee.FeeB)
	ix, err := c.ClaimPositionFee(ctx, client.ClaimPositionFeeParams{Pool: pool, PositionNftMint: nft.PublicKey(), Owner: me})
	if err != nil {
		log.Fatal(err)
	}
	send(ctx, r, "claim position fee", []solana.Instruction{ix}, payer)
}

// setupTokens creates a 6-decimal SPL mint, mints 1,000 tokens to the payer and wraps
// 0.15 SOL into the payer's wrapped SOL account, in one transaction.
func setupTokens(ctx context.Context, r *rpc.Client, payer solana.PrivateKey) solana.PublicKey {
	me := payer.PublicKey()
	mint := solana.NewWallet()
	rent, err := r.GetMinimumBalanceForRentExemption(ctx, token.MINT_SIZE, rpc.CommitmentConfirmed)
	if err != nil {
		log.Fatal(err)
	}
	ataA, _, err := solana.FindAssociatedTokenAddress(me, mint.PublicKey())
	if err != nil {
		log.Fatal(err)
	}
	ataSOL, _, err := solana.FindAssociatedTokenAddress(me, solana.WrappedSol)
	if err != nil {
		log.Fatal(err)
	}
	ixs := []solana.Instruction{
		system.NewCreateAccountInstruction(rent, token.MINT_SIZE, solana.TokenProgramID, me, mint.PublicKey()).Build(),
		token.NewInitializeMint2InstructionBuilder().SetDecimals(6).SetMintAuthority(me).SetMintAccount(mint.PublicKey()).Build(),
		associatedtokenaccount.NewCreateIdempotentInstructionBuilder().SetPayer(me).SetWallet(me).SetMint(mint.PublicKey()).SetTokenProgram(solana.TokenProgramID).Build(),
		token.NewMintToInstruction(1_000_000_000, mint.PublicKey(), ataA, me, nil).Build(),
		associatedtokenaccount.NewCreateIdempotentInstructionBuilder().SetPayer(me).SetWallet(me).SetMint(solana.WrappedSol).SetTokenProgram(solana.TokenProgramID).Build(),
		system.NewTransferInstruction(150_000_000, me, ataSOL).Build(),
		token.NewSyncNativeInstruction(ataSOL).Build(),
	}
	send(ctx, r, "setup tokens", ixs, payer, mint.PrivateKey)
	return mint.PublicKey()
}

// toUint128 converts a non-negative big.Int below 2^128 to a Borsh u128.
func toUint128(x *big.Int) bin.Uint128 {
	lo := new(big.Int).And(x, new(big.Int).SetUint64(math.MaxUint64))
	return bin.Uint128{Lo: lo.Uint64(), Hi: new(big.Int).Rsh(x, 64).Uint64()}
}

// send signs ixs with the first signer as fee payer, sends them, waits for finalized and
// prints the signature. Finalized, so the next step's reads see the result on any RPC node.
func send(ctx context.Context, r *rpc.Client, what string, ixs []solana.Instruction, signers ...solana.PrivateKey) {
	bh, err := r.GetLatestBlockhash(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		log.Fatalf("%s: blockhash: %v", what, err)
	}
	tx, err := solana.NewTransaction(ixs, bh.Value.Blockhash, solana.TransactionPayer(signers[0].PublicKey()))
	if err != nil {
		log.Fatalf("%s: build: %v", what, err)
	}
	if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		for i := range signers {
			if signers[i].PublicKey().Equals(key) {
				return &signers[i]
			}
		}
		return nil
	}); err != nil {
		log.Fatalf("%s: sign: %v", what, err)
	}
	sig, err := r.SendTransactionWithOpts(ctx, tx, rpc.TransactionOpts{PreflightCommitment: rpc.CommitmentConfirmed})
	if err != nil {
		log.Fatalf("%s: send: %v", what, err)
	}
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		res, err := r.GetSignatureStatuses(ctx, false, sig)
		if err != nil || len(res.Value) != 1 || res.Value[0] == nil {
			continue
		}
		if res.Value[0].Err != nil {
			log.Fatalf("%s: %s failed: %v", what, sig, res.Value[0].Err)
		}
		if res.Value[0].ConfirmationStatus == rpc.ConfirmationStatusFinalized {
			fmt.Printf("%s: %s\n", what, sig)
			return
		}
	}
	log.Fatalf("%s: %s not finalized after 60s", what, sig)
}
