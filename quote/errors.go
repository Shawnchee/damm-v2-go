package quote

import "errors"

// Errors named after the program errors they mirror (programs/cp-amm/src/error.rs).
var (
	// ErrAmountIsZero is returned when the swap amount, or the part of a partial fill the pool takes, is zero.
	ErrAmountIsZero = errors.New("damm quote: amount is zero")
	// ErrPoolDisabled is returned when the pool is disabled or not yet active for this caller.
	ErrPoolDisabled = errors.New("damm quote: pool disabled")
	// ErrPriceRangeViolation is returned when an exact-in or exact-out swap would move the price outside the pool's range.
	ErrPriceRangeViolation = errors.New("damm quote: price range violation")
	// ErrMathOverflow is returned when an intermediate value overflows, underflows, divides by zero or fails a cast,
	// as it would on chain (MathOverflow, TypeCastFailed, or an aborting overflow check).
	ErrMathOverflow = errors.New("damm quote: math overflow")
	// ErrUndetermined is returned when the rate limiter's fee sanity check failed, as it would on chain.
	ErrUndetermined = errors.New("damm quote: undetermined error")
	// ErrInvalidPool is returned when the pool holds a value the program rejects, such as an unknown fee mode or fee version.
	ErrInvalidPool = errors.New("damm quote: invalid pool")
	// ErrInvalidParams is returned when the quote parameters are invalid.
	ErrInvalidParams = errors.New("damm quote: invalid parameters")
	// ErrUnsupported is returned when the swap needs something this quote does not compute, such as a transfer fee.
	ErrUnsupported = errors.New("damm quote: unsupported")
)
