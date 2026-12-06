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
- `@codama/renderers-go` 2.1.0 writes option fields inside structs without their Borsh Some/None byte: `PoolFeeParameters.DynamicFee`, `InitializeCustomizablePoolParameters.ActivationPoint`, `InitializePoolParameters.ActivationPoint`, `VestingParameters.CliffPoint` and three fields of `UpdatePoolFeesParameters`. The program misreads or rejects that data (pool creation fails with `InstructionDidNotDeserialize`), so `client.CreateCustomPool` encodes its arguments itself. The generated builders for `initialize_pool`, `initialize_pool_with_dynamic_config`, `lock_position` and `update_pool_fees` still have the bug.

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

## Client

Package `client` builds instructions and reads accounts. Each method finds the accounts its instruction needs (PDAs, token accounts, each mint's token program, the position NFT account) and returns instructions; you set the blockhash, sign and send.

```go
import "github.com/MeteoraAg/damm-v2-go/client"

c, err := client.NewDammClient("https://api.devnet.solana.com")

ixs, err := c.CreateCustomPool(ctx, client.CreateCustomPoolParams{TokenAMint: mintA, TokenBMint: solana.WrappedSol, PositionNftMint: nft1, Creator: creator, Payer: payer,
	BaseFee: basefee.BaseFee{Mode: basefee.TimeSchedulerLinear, TimeScheduler: &cpamm.BorshFeeTimeScheduler{CliffFeeNumerator: 10_000_000}},
	SqrtMinPrice: minSqrt, SqrtMaxPrice: maxSqrt, SqrtPrice: sqrtPrice, Liquidity: liquidity, ActivationType: 1, CollectFeeMode: 0})
pool, err := client.CustomizablePoolAddress(mintA, solana.WrappedSol)

ixs, err = c.CreatePosition(ctx, client.CreatePositionParams{Pool: pool, PositionNftMint: nft2, Owner: owner, Payer: owner})
add, err := c.AddLiquidity(ctx, client.AddLiquidityParams{Pool: pool, PositionNftMint: nft2, Owner: owner, LiquidityDelta: delta, MaxAmountA: maxA, MaxAmountB: maxB})

q, err := c.GetQuote(client.GetQuoteParams{Pool: poolState, AToB: true, SwapMode: quote.ExactIn, Amount: 1_000_000, SlippageBps: 50, CurrentSlot: slot, CurrentTimestamp: now})
ixs, err = c.Swap(ctx, client.SwapParams{Pool: pool, Owner: owner, AToB: true, SwapMode: quote.ExactIn, Amount: 1_000_000, Limit: q.MinimumAmountOut, RateLimited: q.RateLimited})
```

| Method | Returns | Reads over RPC |
| --- | --- | --- |
| `CreateCustomPool` | create payer token accounts, `initialize_customizable_pool` | both mints |
| `CreatePosition` | `create_position` | nothing |
| `AddLiquidity` | create owner token accounts, `add_liquidity` | pool, both mints |
| `RemoveLiquidity` | create owner token accounts, `remove_liquidity` | pool, both mints |
| `GetQuote` | quote, no instruction | nothing |
| `Swap` | create owner token accounts, wrap SOL if the input is wSOL, `swap2` | pool, both mints |
| `ClaimPositionFee` | `claim_position_fee` | pool, both mints |
| `GetPool`, `GetPosition` | decoded accounts | the account |
| `GetPositionsByUser`, `GetUserPositionByPool` | positions whose NFT the user holds | the user's Token-2022 accounts, then their positions |
| `GetUnclaimFee` | fees a claim would pay now | position, pool |

Notes:

- A position is found from its NFT mint: the position is the PDA `["position", mint]` and the NFT starts in the PDA `["position_nft_account", mint]`. If the NFT was moved, pass its account as `PositionNftAccount`.
- `CreatePosition` makes no RPC call and `AddLiquidity` does not read the position, so both can go in one transaction.
- `CreateCustomPool` always passes both mints' token badge PDAs as remaining accounts, as the TypeScript SDK does; the program reads them only for mints that need a badge.
- `Swap` uses `swap2` for all three modes and passes the DAMM v2 program ID when there is no referral. With `RateLimited` set (from the quote), it adds the instructions sysvar as the first remaining account, which the program requires inside a rate limiter window.
- For a Token-2022 mint, pass its current-epoch transfer fee from the mint's `TransferFeeConfig` in `TokenATransferFee` or `TokenBTransferFee`. A non-zero fee returns `ErrUnsupported`. The quote cannot see the mint: passing a zero fee for a mint that has one gives a wrong amount, and the swap then fails its slippage check.
- `ClaimPositionFee` returns one instruction, so it cannot create token accounts: the owner's associated token accounts for both mints must exist.
- Only `Swap` wraps SOL. Wrap it yourself before `CreateCustomPool` or `AddLiquidity` on a wSOL pool. Wrapped SOL received or left over stays wrapped.
- `GetPositionsByUser` makes one `getTokenAccountsByOwner` call (Token-2022 program) and one `getMultipleAccounts` call per 100 positions; NFTs that are not DAMM-owned positions are skipped. Results are sorted by total liquidity, largest first.
- Reads use `confirmed` commitment and check the account's owner and discriminator.

The original functions still work: `instructions.GetPool`, `GetPosition`, `GetPositionsByUser`, `GetUserPositionByPool` and `ClaimPositionFee`. They return the original `common` types and read at the node's default commitment (`finalized`), so a new account shows up after about 13 seconds on a local validator. `instructions.GetPositionsByUser` used to fail when the wallet held any Token-2022 token with a balance of 1 that is not a position NFT; it now skips it. `helpers.GetUnclaimReward` is unchanged and wrong for large fee totals: it reads only 16 of the 32 fee-per-liquidity bytes and does not cap at u64. Use `client.GetUnclaimFee`.

## Tests

Tests that need a local validator are behind the `integration` build tag, so plain `go test ./...` does not build or run them.

```bash
go test ./...                     # no validator needed
go test -tags integration ./...   # starts solana-test-validator
```

The integration tests need `solana-test-validator` on your `PATH` (tested with Agave 3.1.10). Each test starts its own validator on free local ports with a fresh ledger and stops it when the test ends. Nothing connects to devnet or mainnet. If a test run is killed before it cleans up, stop the leftover validator with `pkill solana-test-validator`.

CI (`.github/workflows/ci.yml`) runs on every pull request and every push to `main`: build, `go vet` with and without the `integration` tag, govulncheck, and `go test -tags integration ./...`. It installs only `solana-test-validator` from the Agave 3.1.10 Linux release, checked against a pinned SHA-256, and caches it between runs.

`client` runs every client method on one validator: it creates a pool (SPL token and wSOL, 1% flat fee, fees in both tokens), creates a position and adds liquidity in one transaction, adds more, swaps in all three modes across both directions plus one swap with a referral, claims both positions' fees, removes liquidity, and runs every read. A second pool with a Token-2022 token A checks that each method picks the right token program. It also checks the original read functions against the client and moves a position NFT to another wallet, which then adds liquidity, claims and removes liquidity through `PositionNftAccount`. Each claim pays exactly what `GetUnclaimFee` returned.

`TestSwapMatrix` gives each fee setup a new pool can have its own pool (about 4 minutes):

| Pool | What it checks |
| --- | --- |
| BothToken, OnlyB, Compounding (1% flat) | every swap mode both ways, a referral swap both ways (token A referral for BothToken B to A); OnlyB and Compounding fees all in token B |
| Linear time scheduler, fee falls every slot / every second | the clock moves between quoting and landing, so only the landed-clock quote matches |
| Linear time scheduler (slot activation) | rejected before activation, then period 0, mid-schedule, after the end |
| Exponential time scheduler (timestamp activation) | period 0, mid-schedule, after the end |
| Linear market cap scheduler | starting price, mid-schedule, past the last period, back below the start |
| Exponential market cap scheduler | starting price, mid-schedule, after it expires |
| Dynamic fee | fee rises over three quick buys; references move after the filter period |
| Narrow price range (0.99 to 1.01), BothToken and OnlyB | partial fill stops at each end (OnlyB B to A: fee on input, also with a referral); exact-out past the range fails in quote and program, both ways |
| Token-2022 mint with a 1% transfer fee | the program creates the pool; with the fee read from the mint, the quote returns `ErrUnsupported` |

Every swap is quoted twice. The first quote, at the latest clock, gives the limit the swap is sent with. After the swap lands, the pre-swap pool is quoted again at the transaction's slot and block time, which is the clock the program used. Balances, vault and reserve changes, LP, compounding, protocol and referral fees, and the next sqrt price must equal that second quote exactly. Scheduler steps wait for their point in the schedule and fail if the swap lands outside it.

No new pool can use the rate limiter (the program rejects it), so it is not in this matrix. `TestRateLimiter` instead swaps on a rate-limiter pool cloned unedited from mainnet. The validator's clock is real time and this pool's window (activation timestamp plus `max_limiter_duration`) has ended, so the test proves the post-window fee only: swaps in all three modes, B to A and A to B, equal the quote, and the quote marks none of them rate limited (so no instructions sysvar is sent). Quotes of a 0.01 SOL and a 4 SOL buy (four times the limiter's reference amount) on the same pool state give the same fee rate. The size-based fee inside a window, and `Swap` adding the instructions sysvar for it, are not tested on the validator; the fee is checked offline against the program's code only, in the 913 quote vectors below.

`internal/testvalidator/testdata/ratelimiter` holds the cloned accounts as `solana account` JSON dumps (public on-chain data, no keys), loaded at genesis with `--account-dir`. They were dumped from mainnet on 2026-12-06 (UTC) between slots 478009128 and 478009141:

| Account | Address |
| --- | --- |
| Pool (OnlyB fees, timestamp activation) | `4KZHM9qhtKBBFeNkjXviqHA7HDbfqgRquyTN2SgvNCsH` |
| Token A mint (SPL Token) | `CpAVM4LZC1ghe4dmntJHecW8i1itVNGwp4fj3s2Eq7rQ` |
| Token A vault | `Gm5NmdjAMu1qXSZGk9QeDpJnds4P54x14Jig1DzB4Eit` |
| Token B vault (wrapped SOL) | `5WhZKWXhGkAsw5gTsLXHWdSiYDSSrVy4NRZS95KnEgmQ` |

To refresh them:

```bash
cd internal/testvalidator/testdata/ratelimiter
for a in 4KZHM9qhtKBBFeNkjXviqHA7HDbfqgRquyTN2SgvNCsH CpAVM4LZC1ghe4dmntJHecW8i1itVNGwp4fj3s2Eq7rQ \
  Gm5NmdjAMu1qXSZGk9QeDpJnds4P54x14Jig1DzB4Eit 5WhZKWXhGkAsw5gTsLXHWdSiYDSSrVy4NRZS95KnEgmQ; do
  solana account -um $a --output json --output-file $a.json
done
```

The pool is live on mainnet, so a refresh may change its reserves; the swap amounts in `TestRateLimiter` may then need updating.

The validator loads the program binary from `internal/testvalidator/testdata`, dumped from mainnet on 2026-12-05 (UTC) at slot 477684258:

| File | Program | Last deployed in slot | SHA-256 |
| --- | --- | --- | --- |
| `cp_amm.so` | `cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG` | 457080014 | `967ff9fb161eec2e62f66d2c899100739fb747c445f697b8625c86b31b9a2022` |

To check or refresh it:

```bash
cd internal/testvalidator/testdata
shasum -a 256 -c programs.sha256
solana program dump -um cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG cp_amm.so
shasum -a 256 cp_amm.so > programs.sha256
```

### Quote test vectors

`quote/testdata/swap_quote_vectors.json` holds 913 swap results computed by the program crate's own swap path at release 0.2.5 (commit `5398b5c`), on the two mainnet pool fixtures in that repo and on copies with other fee settings. The generator follows the program's swap instruction step for step, and checks each result against the repo's `rust-sdk` quote; `notes` lists the cases where only the program fails. `go test ./quote` checks every field. `basefee/testdata/base_fee_vectors.json` holds one base fee per mode in both encodings, made with the program's own conversion. The generator's `Cargo.lock` is the program's own lock at that commit, so every crate version matches. To regenerate both:

```bash
git clone https://github.com/MeteoraAg/damm-v2 /tmp/damm && git -C /tmp/damm checkout 5398b5c
cd quote/testdata/goldengen
cargo run --release --locked -- quote /tmp/damm/rust-sdk/fixtures ../swap_quote_vectors.json
cargo run --release --locked -- codec ../../../basefee/testdata/base_fee_vectors.json
```
