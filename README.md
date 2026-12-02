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

- The pool base fee (32 bytes) and the creation base fee (27 bytes) are plain byte arrays. Encoding and decoding them per fee mode is done by hand.
- Not generated: the pool and event authority PDAs, the fixed pool authority address, events, and the IDL constants.
- The IDL is one release behind the program source, so instructions added since then have no generated builder.
