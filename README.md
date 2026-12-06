# damm-v2-go

Go SDK for Meteora's DAMM v2 program: create pools and positions, add and remove liquidity, quote swaps offline, swap, and claim position fees.

- Program: `cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG` (same address on mainnet and devnet)
- Built on [solana-go](https://github.com/gagliardetto/solana-go) v1.26.0

## Install

```bash
go get github.com/MeteoraAg/damm-v2-go
```

Needs Go 1.26 or later. Until this is merged upstream, point the module at the fork:

```bash
go mod edit -replace github.com/MeteoraAg/damm-v2-go=github.com/Shawnchee/damm-v2-go@<commit>
go mod tidy
```

## Set up the client

```go
import "github.com/MeteoraAg/damm-v2-go/client"

c, err := client.NewDammClient("https://api.devnet.solana.com")
```

Methods return instructions, not transactions. Each one finds the PDAs, token accounts, token programs and position NFT accounts it needs. You set the blockhash, sign and send.

## Methods

```go
// New pool with its own fee settings, plus the creator's first position.
// The position NFT keypair signs. The payer's token accounts fund the liquidity.
ixs, err := c.CreateCustomPool(ctx, client.CreateCustomPoolParams{
	TokenAMint: mintA, TokenBMint: solana.WrappedSol, PositionNftMint: nft1,
	Creator: creator, Payer: payer,
	BaseFee: basefee.BaseFee{Mode: basefee.TimeSchedulerLinear,
		TimeScheduler: &cp_amm.BorshFeeTimeScheduler{CliffFeeNumerator: 10_000_000}}, // 1%
	SqrtMinPrice: minSqrt, SqrtMaxPrice: maxSqrt, SqrtPrice: sqrtPrice,
	Liquidity: liquidity, ActivationType: 0, CollectFeeMode: 0, // slot, both tokens
})
poolKey, err := client.CustomizablePoolAddress(mintA, solana.WrappedSol)

// New position, then liquidity. They can go in the same transaction.
ixs, err = c.CreatePosition(ctx, client.CreatePositionParams{Pool: poolKey, PositionNftMint: nft2, Owner: owner, Payer: owner})
add, err := c.AddLiquidity(ctx, client.AddLiquidityParams{Pool: poolKey, PositionNftMint: nft2, Owner: owner, LiquidityDelta: delta, MaxAmountA: maxA, MaxAmountB: maxB})
ixs = append(ixs, add...)
ixs, err = c.RemoveLiquidity(ctx, client.RemoveLiquidityParams{Pool: poolKey, PositionNftMint: nft2, Owner: owner, LiquidityDelta: part, MinAmountA: minA, MinAmountB: minB})

// Quote offline, then swap with the quote's limit.
q, err := c.GetQuote(client.GetQuoteParams{
	Pool: pool, AToB: true, // pool from GetPool
	SwapMode: quote.ExactIn, Amount: 1_000_000, SlippageBps: 50,
	CurrentSlot: slot, CurrentTimestamp: unixTime,
})
ixs, err = c.Swap(ctx, client.SwapParams{
	Pool: poolKey, Owner: owner, AToB: true, SwapMode: quote.ExactIn,
	Amount: 1_000_000, Limit: q.MinimumAmountOut, RateLimited: q.RateLimited,
})

// Fees.
ix, err := c.ClaimPositionFee(ctx, client.ClaimPositionFeeParams{Pool: poolKey, PositionNftMint: nft2, Owner: owner})

// Reads.
positionKey, nftAccount, err := client.PositionAddresses(nft2)    // from the NFT mint
pool, err := c.GetPool(ctx, poolKey)                              // *cp_amm.Pool
position, err := c.GetPosition(ctx, positionKey)                  // *cp_amm.Position
all, err := c.GetPositionsByUser(ctx, owner)                      // largest liquidity first
mine, err := c.GetUserPositionByPool(ctx, poolKey, owner)
fee, err := c.GetUnclaimFee(ctx, positionKey)                     // what a claim pays now
```

| Method | Builds | Reads over RPC |
| --- | --- | --- |
| `CreateCustomPool` | payer token accounts, `initialize_customizable_pool` | both mints |
| `CreatePosition` | `create_position` | nothing |
| `AddLiquidity`, `RemoveLiquidity` | owner token accounts, add or remove | pool, both mints |
| `GetQuote` | a quote, no instruction | nothing |
| `Swap` | owner token accounts, SOL wrap when the input is wSOL, `swap2` | pool, both mints |
| `ClaimPositionFee` | `claim_position_fee` | pool, both mints |
| `GetPool`, `GetPosition` | decoded accounts | the account |
| `GetPositionsByUser`, `GetUserPositionByPool` | positions whose NFT the user holds | the user's NFTs, their positions |
| `GetUnclaimFee` | fees a claim would pay | position, pool |

### Quote

`GetQuote` ports the program's swap (release 0.2.5, what mainnet runs) with its integer math and rounding, so it gives the same result as the swap. It takes the slot and timestamp, so it never calls RPC. It covers:

- exact in, exact out and partial fill, both directions
- linear and exponential time schedulers, linear and exponential market cap schedulers, the rate limiter (existing pools only), the dynamic fee
- fees in both tokens, in token B only, and compounding
- with or without a referral

It returns the amounts in and out, min out or max in after slippage, the total fee and the next sqrt price. If a pool uses something it can't price, it returns an error, never an approximate amount. That includes a non-zero Token-2022 transfer fee and a swap before the pool's activation point (alpha vault early access isn't supported).

### Base fee codec

A pool stores its base fee as 32 bytes and pool creation takes 27. Both layouts depend on the fee mode. Package `basefee` converts them:

```go
bf, err := basefee.DecodePool(pool.PoolFees.BaseFee.BaseFeeInfo) // 32 bytes -> BaseFee
params, err := bf.Parameters()                                   // BaseFee -> 27 bytes
```

### Notes

- A position is keyed by its NFT mint. If the NFT moved to another account, pass it as `PositionNftAccount`.
- `Swap` passes the DAMM v2 program ID when there's no referral. With `RateLimited` (from the quote) it adds the instructions sysvar the program needs inside a rate limiter window.
- For a Token-2022 mint, pass its transfer fee to `GetQuote`, or a zero `TransferFee` if it has none. The quote can't see the mint: a zero fee for a mint that has one gives a wrong amount, and the swap then fails its slippage check.
- Only `Swap` wraps SOL. Wrap it yourself before `CreateCustomPool` or `AddLiquidity` on a wSOL pool. `Swap` wraps the input from native SOL even if you already hold wSOL. Wrapped SOL you receive stays wrapped.
- `ClaimPositionFee` returns one instruction, so the owner's token accounts for both mints must already exist.
- Reads use `confirmed` and check the account's owner and type.

## Example

`examples/devnet` creates a pool, creates a position, adds liquidity, gets a quote, swaps and claims the position fee, printing each transaction signature.

```bash
solana airdrop 1 --url devnet   # the keypair needs about 0.3 devnet SOL
RPC_URL=https://api.devnet.solana.com KEYPAIR_PATH=~/.config/solana/id.json go run ./examples/devnet
```

## Use with an AI agent

Paste this into your coding agent (Claude Code, Cursor, etc.):

```text
Integrate github.com/MeteoraAg/damm-v2-go into this Go service.
- Read its README and examples/devnet/main.go first, and follow them.
- Use package client (NewDammClient). Methods return instructions; we set the blockhash, sign and send.
- Flow: CreateCustomPool, CreatePosition, AddLiquidity, GetPool, GetQuote, Swap, ClaimPositionFee.
- Quote with the current slot and block time, and pass the quote's MinimumAmountOut
  (or MaximumAmountIn for exact out) as the swap Limit, and its RateLimited as RateLimited.
  Never compute amounts yourself.
- If the quote returns an error, surface it. Don't retry with a guessed amount.
- Read the RPC URL and keypair path from env vars. Never hardcode or log keys.
- Test on devnet or a local validator first.
```

## Tests

```bash
go test ./...                     # unit tests, no validator
go test -tags integration ./...   # also runs the local validator tests
```

The integration tests need `solana-test-validator` on your `PATH` (tested with Agave 3.1.10). Each test starts its own validator with `cp_amm.so` from `internal/testvalidator/testdata`. Nothing touches devnet or mainnet. If a run is killed mid-test, clean up with `pkill solana-test-validator`.

- `TestClient` runs every client method: pools (SPL and Token-2022), positions, add and remove liquidity, swaps in all modes both ways, referral, fee claims equal to `GetUnclaimFee`, and every read.
- `TestSwapMatrix` gives each new-pool fee setup its own pool: all three fee collection modes, the four schedulers at several points, the dynamic fee, and partial fills at the edge of a price range.
- `TestRateLimiter` and `TestRateLimiterInWindow` swap on a rate-limiter pool cloned from mainnet (new pools can't use the rate limiter). Its window has ended, so the in-window test loads a copy with only the activation time moved to a minute ago. In-window pricing is release 0.2.5 behaviour; the unreleased program removes it.
- `go test ./quote` checks the quote against 913 results from the program's own swap code.

Every swap must equal its quote exactly, at the slot and block time the transaction landed in.

CI runs build, vet (with and without the `integration` tag), govulncheck and all tests on every pull request.

## Generated code

`clients/go` is generated with Codama from `idl/cp_amm.json` (IDL 0.2.5, from the TypeScript SDK). Don't edit it by hand. To regenerate (last run with anchor-cli 1.2.1 and Node.js 24.22.0):

```bash
npm ci && anchor codama generate -l go -p clients idl/cp_amm.json
```

Import it as `cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"`.

- The Go renderer (2.1.0) drops the `Some`/`None` byte for option fields inside structs, so pool creation fails with `InstructionDidNotDeserialize`. `CreateCustomPool` encodes its data itself. The generated builders for `initialize_pool`, `initialize_pool_with_dynamic_config`, `lock_position` and `update_pool_fees` still have the bug.
- Hand-written, not generated: the base fee codec (the generated pod types expect an account discriminator these bytes don't have), the pool and position PDAs.

## Original functions

The original `instructions`, `common` and `helpers` functions still work with the same signatures. The original reads, structs, decoders and `GetUnclaimReward` are marked `Deprecated` in favour of `client`. The older examples in `examples/*.go` use them; each has a commented-out `main`. Tests check they build the same instruction and read the same values as the client. They read at `finalized`, so new accounts show up a few seconds later.

- Fixed: `instructions.GetPositionsByUser` failed when a wallet held any Token-2022 token with a balance of 1 that wasn't a position NFT.
- Not fixed, deprecated: `helpers.GetUnclaimReward` reads only 16 of the 32 fee-per-liquidity bytes and doesn't cap at u64. Use `client.GetUnclaimFee`.

## Test data

Refresh the cloned rate-limiter accounts (the pool is live, so swap amounts may need updating):

```bash
cd internal/testvalidator/testdata/ratelimiter
for a in 4KZHM9qhtKBBFeNkjXviqHA7HDbfqgRquyTN2SgvNCsH CpAVM4LZC1ghe4dmntJHecW8i1itVNGwp4fj3s2Eq7rQ \
  Gm5NmdjAMu1qXSZGk9QeDpJnds4P54x14Jig1DzB4Eit 5WhZKWXhGkAsw5gTsLXHWdSiYDSSrVy4NRZS95KnEgmQ; do
  solana account -um $a --output json --output-file $a.json
done
```

Check or refresh the program binary (dumped from mainnet on 2026-12-05):

```bash
cd internal/testvalidator/testdata
shasum -a 256 -c programs.sha256
solana program dump -um cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG cp_amm.so
shasum -a 256 cp_amm.so > programs.sha256
```

Regenerate the quote and base fee vectors (program release 0.2.5, commit `5398b5c`):

```bash
git clone https://github.com/MeteoraAg/damm-v2 /tmp/damm && git -C /tmp/damm checkout 5398b5c
cd quote/testdata/goldengen
cargo run --release --locked -- quote /tmp/damm/rust-sdk/fixtures ../swap_quote_vectors.json
cargo run --release --locked -- codec ../../../basefee/testdata/base_fee_vectors.json
```
