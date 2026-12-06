package quote

import (
	"math/big"
	"math/bits"

	bin "github.com/gagliardetto/binary"
)

// Values above u64 live in *big.Int. Each helper fails where the program's
// checked arithmetic or integer casts fail, so the quote errors when the swap would.

var (
	maxU64  = new(big.Int).SetUint64(^uint64(0))
	maxU128 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))
	maxU256 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	oneQ64  = new(big.Int).Lsh(big.NewInt(1), 64)
)

type rounding int

const (
	roundDown rounding = iota
	roundUp
)

func bigU64(x uint64) *big.Int { return new(big.Int).SetUint64(x) }

func bigU128(x bin.Uint128) *big.Int {
	return new(big.Int).Or(new(big.Int).Lsh(bigU64(x.Hi), 64), bigU64(x.Lo))
}

func toU64(x *big.Int) (uint64, error) {
	if x.Sign() < 0 || x.Cmp(maxU64) > 0 {
		return 0, ErrMathOverflow
	}
	return x.Uint64(), nil
}

// checkU128 fails if x is outside u128, like a checked u128 op or a U256-to-u128 cast.
func checkU128(x *big.Int) (*big.Int, error) {
	if x.Sign() < 0 || x.Cmp(maxU128) > 0 {
		return nil, ErrMathOverflow
	}
	return x, nil
}

// checkU256 fails if x is outside U256, like a checked U256 op.
func checkU256(x *big.Int) (*big.Int, error) {
	if x.Sign() < 0 || x.Cmp(maxU256) > 0 {
		return nil, ErrMathOverflow
	}
	return x, nil
}

func addU64(a, b uint64) (uint64, error) {
	s, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return 0, ErrMathOverflow
	}
	return s, nil
}

func subU64(a, b uint64) (uint64, error) {
	if b > a {
		return 0, ErrMathOverflow
	}
	return a - b, nil
}

func mulU64(a, b uint64) (uint64, error) {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return 0, ErrMathOverflow
	}
	return lo, nil
}

// mulDivU64 is x*y/d in u128, cast to u64 (utils_math.rs safe_mul_div_cast_u64).
func mulDivU64(x, y, d uint64, r rounding) (uint64, error) {
	if d == 0 {
		return 0, ErrMathOverflow
	}
	return toU64(divRound(new(big.Int).Mul(bigU64(x), bigU64(y)), bigU64(d), r))
}

// divRound divides non-negative a by positive d.
func divRound(a, d *big.Int, r rounding) *big.Int {
	q, m := new(big.Int).QuoRem(a, d, new(big.Int))
	if r == roundUp && m.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// mulDivU256 is x*y/d computed in U512 and checked to fit U256 (u128x128_math.rs mul_div_u256).
func mulDivU256(x, y, d *big.Int, r rounding) (*big.Int, error) {
	if d.Sign() == 0 {
		return nil, ErrMathOverflow
	}
	return checkU256(divRound(new(big.Int).Mul(x, y), d, r))
}

// shlDiv is (x << offset) / y, checked to fit u128 (u128x128_math.rs shl_div).
func shlDiv(x, y *big.Int, offset uint, r rounding) (*big.Int, error) {
	if y.Sign() == 0 {
		return nil, ErrMathOverflow
	}
	return checkU128(divRound(new(big.Int).Lsh(x, offset), y, r))
}

// sqrtU256 is the floor square root, as utils_math.rs sqrt_u256 computes it digit by digit.
func sqrtU256(x *big.Int) *big.Int { return new(big.Int).Sqrt(x) }
