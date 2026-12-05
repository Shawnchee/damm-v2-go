# Meteora DAMM V2 Examples in Go

## Overview

This repository contains examples of how to use the Meteora DAMM V2 program in Go. Powered by [solana-go](https://github.com/gagliardetto/solana-go).

## Prerequisites

- [Download Go](https://go.dev/doc/install)

## Usage

1. Install dependencies

```bash
go mod tidy
```

2. Run the examples

Before running the examples, you need to:

1. Set the private keys and public keys in the examples.
2. Set the RPC endpoint in the examples.
3. Uncomment the `main()` function in the examples.

```bash
go run examples/<file-name>.go
```

## Examples

- [Claim position fee](./examples/claim_position_fee.go)
- [Get all position NFT accounts by owner](./examples/get_all_position_nft_account_by_owner.go)
- [Get pool](./examples/get_pool.go)
- [Get position](./examples/get_position.go)
- [Get positions by user](./examples/get_positions_by_user.go)
- [Get unclaim reward](./examples/get_unclaim_reward.go)
- [Get user position by pool](./examples/get_user_position_by_pool.go)

## Generated client

`clients/go` is generated with [Codama](https://github.com/codama-idl/codama) from the program IDL in `idl/cp_amm.json` (version 0.2.5, copied from the TypeScript SDK). Do not edit it by hand.

The Go package is named `cp_amm` but its folder is `clients/go`, so import it with an alias:

```go
import cpamm "github.com/MeteoraAg/damm-v2-go/clients/go"
```

To regenerate it, run this from the repo root (last run with anchor-cli 1.2.1 and Node.js 24.22.0):

```bash
npm ci && anchor codama generate -l go -p clients idl/cp_amm.json
```

`npm ci` installs the Codama versions pinned in `package-lock.json`, so the output is reproducible and anchor does not stop to ask before installing them.

Known limits:

- The pool base fee (32 bytes) and the creation base fee (27 bytes) are plain byte arrays. Package `basefee` decodes and encodes them per fee mode, by hand: the generated `PodAligned*` types expect an account discriminator that these bytes do not have.
- Not generated: the pool and event authority PDAs, the fixed pool authority address, events, and the IDL constants.
- The IDL is one release behind the program source, so instructions added since then have no generated builder.

## Base fee codec

The base fee's layout depends on its mode: time scheduler (linear or exponential), market cap scheduler (linear or exponential), or rate limiter. A pool stores it as 32 pod-aligned bytes; pool creation takes 27 Borsh bytes.

```go
bf, err := basefee.DecodePool(pool.PoolFees.BaseFee.BaseFeeInfo) // 32 bytes
// bf.Mode, and one of bf.TimeScheduler, bf.RateLimiter, bf.MarketCapScheduler

params, err := bf.Parameters()                // 27 bytes, for pool creation
same, err := basefee.DecodeParameters(params) // and back
```

## Swap quote

Package `quote` computes a swap's result offline with the program's integer math and rounding. Pass the decoded pool and the current slot and timestamp; no RPC call is made.

```go
q, err := quote.GetQuote(quote.GetQuoteParams{
	Pool:             pool, // *cpamm.Pool
	AToB:             true,
	SwapMode:         quote.ExactIn,
	Amount:           1_000_000_000,
	SlippageBps:      50,
	CurrentSlot:      slot,
	CurrentTimestamp: unixTime,
})
// q.AmountIn, q.AmountOut, q.MinimumAmountOut, q.MaximumAmountIn, q.TotalFee, q.NextSqrtPrice
```

It ports the swap path of program release 0.2.5, which is what mainnet runs (the deployed binary still has the rate limiter's single-swap check, removed from the source after that release). It covers exact-in, partial-fill and exact-out swaps in both directions; the BothToken, OnlyB and Compounding fee collection modes; all five base fee modes, including the rate limiter's size-based fee on existing pools; the dynamic fee; fee versions 0 and 1; and referral fees. Protocol and referral shares are read from the pool. `TotalFee` is the claiming, compounding, protocol and referral fees added together; each is also returned. Slippage bounds round down, as in the TypeScript SDK. `RateLimited` is true when the rate limiter prices the swap; the program then requires the instructions sysvar as the first remaining account and no other swap on that pool in the same transaction.

It returns an error instead of an amount when the program would fail the swap, including the checks the program runs after the swap math. It also returns an error before the pool's activation point (the whitelisted vault's early access is not supported) and when a mint has a non-zero Token-2022 transfer fee, which it does not compute. For a Token-2022 mint, pass its transfer fee, or a zero `TransferFee` if it has none.

## Tests

```bash
go test ./...
```

### Quote test vectors

`quote/testdata/swap_quote_vectors.json` holds 913 swap results computed by the program crate's own swap path at release 0.2.5 (commit `5398b5c`), on the two mainnet pool fixtures in that repo and on copies with other fee settings. The generator follows the program's swap instruction step for step, and checks each result against the repo's `rust-sdk` quote; `notes` lists the cases where only the program fails. `go test ./quote` checks every field. `basefee/testdata/base_fee_vectors.json` holds one base fee per mode in both encodings, made with the program's own conversion. The generator's `Cargo.lock` is the program's own lock at that commit, so every crate version matches. To regenerate both:

```bash
git clone https://github.com/MeteoraAg/damm-v2 /tmp/damm && git -C /tmp/damm checkout 5398b5c
cd quote/testdata/goldengen
cargo run --release --locked -- quote /tmp/damm/rust-sdk/fixtures ../swap_quote_vectors.json
cargo run --release --locked -- codec ../../../basefee/testdata/base_fee_vectors.json
```
