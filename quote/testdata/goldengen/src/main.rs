// Writes golden vectors computed by the DAMM v2 program crate (release 0.2.5).
// Usage (output goes to a file: the program logs math errors to stdout):
//   goldengen quote <program repo>/rust-sdk/fixtures ../swap_quote_vectors.json
//   goldengen codec ../../../basefee/testdata/base_fee_vectors.json
use cp_amm::{
    base_fee::{
        base_fee_parameters_to_base_fee_info, fee_market_cap_scheduler::PodAlignedFeeMarketCapScheduler,
        fee_rate_limiter::PodAlignedFeeRateLimiter, fee_time_scheduler::PodAlignedFeeTimeScheduler,
        PodAlignedBaseFeeSerde,
    },
    params::{fee_parameters::BaseFeeParameters, swap::TradeDirection},
    state::{fee::FeeMode, CollectFeeMode, Pool, SwapResult2},
    CompoundingLiquidity, LiquidityHandler,
};
use rust_sdk::{quote_exact_in, quote_exact_out, quote_partial_fill_in};
use serde_json::{json, Value};
use std::panic::{catch_unwind, AssertUnwindSafe};

const MACK_USDC: &str = "3u2BK3ykdjv1hAeGQwAkZMxjb4otV5yvW7g72uviCaZZ";
const SOL_USDC: &str = "CGPxT5d1uf9a8cKVJuZaJAU76t2EfLGbTmRbfvLLZp5j";

fn load(dir: &str, addr: &str) -> (Vec<u8>, Pool) {
    let b = std::fs::read(format!("{dir}/{addr}.bin")).unwrap();
    (b[..8].to_vec(), bytemuck::pod_read_unaligned(&b[8..]))
}

fn hex(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02x}")).collect()
}

#[derive(Clone, Copy, PartialEq)]
enum Mode {
    ExactIn = 0,
    PartialFill = 1,
    ExactOut = 2,
}

struct Case {
    name: String,
    mode: Mode,
    a_to_b: bool,
    amount: u64,
    referral: bool,
    offset: i64,
}

fn case(name: &str, mode: Mode, a_to_b: bool, amount: u64, referral: bool, offset: i64) -> Case {
    Case { name: name.into(), mode, a_to_b, amount, referral, offset }
}

fn e<E: std::fmt::Debug>(err: E) -> String {
    error_name(&format!("{err:?}"))
}

fn error_name(msg: &str) -> String {
    if let Some(i) = msg.find("error_name: \"") {
        let rest = &msg[i + 13..];
        return rest[..rest.find('"').unwrap()].to_string();
    }
    panic!("unmapped error: {msg}");
}

// Mirrors ix_p_swap.rs p_handle_swap for a payer that is not the whitelisted vault and mints
// without transfer fees: the same checks, state updates and results, in the same order.
fn program_swap(pool: &Pool, c: &Case, slot: u64, ts: u64) -> Result<SwapResult2, String> {
    let mut pool = *pool;
    let current_point = match pool.activation_type {
        0 => slot,
        1 => ts,
        _ => return Err("InvalidActivationType".into()),
    };
    // pool_action_access/permissionless.rs can_swap
    if pool.pool_status != 0 || current_point < pool.activation_point {
        return Err("PoolDisabled".into());
    }
    pool.update_layout_version_if_needed().map_err(e)?;
    if c.amount == 0 {
        return Err("AmountIsZero".into());
    }
    pool.update_pre_swap(ts).map_err(e)?;
    let cfm = CollectFeeMode::try_from(pool.collect_fee_mode).map_err(|_| "TypeCastFailed".to_string())?;
    let dir = if c.a_to_b { TradeDirection::AtoB } else { TradeDirection::BtoA };
    let fee_mode = FeeMode::get_fee_mode(cfm, dir, c.referral);
    let mut r = match c.mode {
        Mode::ExactIn => pool.get_swap_result_from_exact_input(c.amount, &fee_mode, dir, current_point),
        Mode::PartialFill => pool.get_swap_result_from_partial_input(c.amount, &fee_mode, dir, current_point),
        Mode::ExactOut => pool.get_swap_result_from_exact_output(c.amount, &fee_mode, dir, current_point),
    }
    .map_err(e)?;
    if c.mode == Mode::PartialFill && r.included_fee_input_amount == 0 {
        return Err("AmountIsZero".into());
    }
    pool.apply_swap_result(&r, &fee_mode, dir, ts).map_err(e)?;
    r.next_sqrt_price = pool.sqrt_price;
    Ok(r)
}

fn sdk_quote(pool: &Pool, c: &Case, slot: u64, ts: u64) -> Result<SwapResult2, String> {
    let f = match c.mode {
        Mode::ExactIn => quote_exact_in::get_quote,
        Mode::PartialFill => quote_partial_fill_in::get_quote,
        Mode::ExactOut => quote_exact_out::get_quote,
    };
    f(pool, ts, slot, c.amount, c.a_to_b, c.referral).map_err(|e| e.to_string())
}

// Runs f, turning a panic (an overflow check or assert, which aborts the program) into "Panic".
fn guarded<T>(f: impl FnOnce() -> Result<T, String>) -> Result<T, String> {
    let prev = std::panic::take_hook();
    std::panic::set_hook(Box::new(|_| {}));
    let r = catch_unwind(AssertUnwindSafe(f)).unwrap_or_else(|_| Err("Panic".into()));
    std::panic::set_hook(prev);
    r
}

fn run(pool: &Pool, c: &Case, notes: &mut Vec<String>, scenario: &str) -> Value {
    let point = (pool.activation_point as i64 + c.offset) as u64;
    // The clock the pool does not use gets a different value, so reading the wrong one shows.
    let (slot, ts) = if pool.activation_type == 0 { (point, point + 10_000_000) } else { (point + 10_000_000, point) };
    let prog = guarded(|| program_swap(pool, c, slot, ts));
    let sdk = guarded(|| sdk_quote(pool, c, slot, ts));
    match (&prog, &sdk) {
        (Ok(p), Ok(s)) => assert_eq!(p, s, "{scenario}/{}: program flow and rust-sdk differ", c.name),
        (Ok(_), Err(s)) => notes.push(format!("{scenario}/{}: rust-sdk fails ({s}), program succeeds", c.name)),
        (Err(p), Ok(_)) => notes.push(format!("{scenario}/{}: program fails ({p}), rust-sdk succeeds", c.name)),
        _ => {}
    }
    let mut v = json!({
        "name": c.name, "swap_mode": c.mode as u8, "a_to_b": c.a_to_b, "amount": c.amount,
        "has_referral": c.referral, "current_slot": slot, "current_timestamp": ts,
    });
    match prog {
        Ok(s) => {
            v["expected"] = json!({
                "included_fee_input_amount": s.included_fee_input_amount,
                "excluded_fee_input_amount": s.excluded_fee_input_amount,
                "amount_left": s.amount_left,
                "output_amount": s.output_amount,
                "next_sqrt_price": s.next_sqrt_price.to_string(),
                "claiming_fee": s.claiming_fee,
                "compounding_fee": s.compounding_fee,
                "protocol_fee": s.protocol_fee,
                "referral_fee": s.referral_fee,
            });
        }
        Err(e) => v["error"] = json!(e),
    }
    v
}

fn scenario(name: &str, disc: &[u8], pool: &Pool, cases: &[Case], notes: &mut Vec<String>) -> Value {
    let mut b = disc.to_vec();
    b.extend_from_slice(bytemuck::bytes_of(pool));
    json!({
        "name": name,
        "pool": hex(&b),
        "cases": cases.iter().map(|c| run(pool, c, notes, name)).collect::<Vec<_>>(),
    })
}

// Every mode, both directions, with and without referral, plus edge amounts.
// buy_* are B to A, sell_* are A to B; *_out are output amounts.
fn standard_cases(sell: u64, buy: u64, sell_out: u64, buy_out: u64, offset: i64) -> Vec<Case> {
    use Mode::*;
    let mut v = vec![];
    for referral in [false, true] {
        let r = if referral { "_referral" } else { "" };
        v.push(case(&format!("exact_in_a_to_b{r}"), ExactIn, true, sell, referral, offset));
        v.push(case(&format!("exact_in_b_to_a{r}"), ExactIn, false, buy, referral, offset));
        v.push(case(&format!("partial_fill_a_to_b{r}"), PartialFill, true, sell, referral, offset));
        v.push(case(&format!("partial_fill_b_to_a{r}"), PartialFill, false, buy, referral, offset));
        v.push(case(&format!("exact_out_a_to_b{r}"), ExactOut, true, sell_out, referral, offset));
        v.push(case(&format!("exact_out_b_to_a{r}"), ExactOut, false, buy_out, referral, offset));
    }
    v.push(case("exact_in_one_unit_a_to_b", ExactIn, true, 1, false, offset));
    v.push(case("exact_in_one_unit_b_to_a", ExactIn, false, 1, false, offset));
    v.push(case("exact_out_one_unit_b_to_a", ExactOut, false, 1, false, offset));
    v.push(case("exact_in_zero", ExactIn, true, 0, false, offset));
    v.push(case("exact_out_zero", ExactOut, false, 0, false, offset));
    v
}

// Amounts past the price range or the reserves.
fn range_cases(offset: i64) -> Vec<Case> {
    use Mode::*;
    let big = u64::MAX / 4;
    vec![
        case("exact_in_past_range_a_to_b", ExactIn, true, big, false, offset),
        case("exact_in_past_range_b_to_a", ExactIn, false, big, false, offset),
        case("partial_fill_past_range_a_to_b", PartialFill, true, big, false, offset),
        case("partial_fill_past_range_b_to_a", PartialFill, false, big, false, offset),
        case("partial_fill_past_range_b_to_a_referral", PartialFill, false, big, true, offset),
        case("exact_out_more_than_reserve_a_to_b", ExactOut, true, big, false, offset),
        case("exact_out_more_than_reserve_b_to_a", ExactOut, false, big, false, offset),
    ]
}

fn reserves(pool: &Pool) -> (u64, u64) {
    let mut p = *pool;
    p.update_layout_version_if_needed().unwrap();
    (p.token_a_amount, p.token_b_amount)
}

// Amounts sized from the pool's reserves: about 0.1% and 1% of each side.
fn sized_cases(pool: &Pool, offset: i64) -> Vec<Case> {
    let (a, b) = reserves(pool);
    standard_cases(a / 1000, b / 1000, b / 100, a / 100, offset)
}

fn set_time_scheduler(p: &mut Pool, cliff: u64, periods: u16, freq: u64, reduction: u64, mode: u8) {
    let s = PodAlignedFeeTimeScheduler {
        cliff_fee_numerator: cliff, base_fee_mode: mode, number_of_period: periods,
        period_frequency: freq, reduction_factor: reduction, ..Default::default()
    };
    p.pool_fees.base_fee.base_fee_info.data.copy_from_slice(bytemuck::bytes_of(&s));
}

fn set_market_cap(p: &mut Pool, cliff: u64, periods: u16, step_bps: u32, expiry: u32, reduction: u64, mode: u8) {
    let s = PodAlignedFeeMarketCapScheduler {
        cliff_fee_numerator: cliff, base_fee_mode: mode, number_of_period: periods,
        sqrt_price_step_bps: step_bps, scheduler_expiration_duration: expiry, reduction_factor: reduction,
        ..Default::default()
    };
    p.pool_fees.base_fee.base_fee_info.data.copy_from_slice(bytemuck::bytes_of(&s));
}

fn set_rate_limiter(p: &mut Pool, cliff: u64, inc_bps: u16, duration: u32, max_bps: u32, reference: u64) {
    let s = PodAlignedFeeRateLimiter {
        cliff_fee_numerator: cliff, base_fee_mode: 2, fee_increment_bps: inc_bps,
        max_limiter_duration: duration, max_fee_bps: max_bps, reference_amount: reference, ..Default::default()
    };
    p.pool_fees.base_fee.base_fee_info.data.copy_from_slice(bytemuck::bytes_of(&s));
}

fn to_compounding(p: &mut Pool, bps: u16) {
    let info = cp_amm::get_initial_pool_information(CollectFeeMode::Compounding, 0, 0, p.sqrt_price, p.liquidity).unwrap();
    p.collect_fee_mode = CollectFeeMode::Compounding.into();
    p.pool_fees.compounding_fee_bps = bps;
    p.token_a_amount = info.token_a_amount;
    p.token_b_amount = info.token_b_amount;
    p.sqrt_price = info.sqrt_price;
    p.sqrt_min_price = 0;
    p.sqrt_max_price = u128::MAX;
    p.layout_version = 1;
    let h = CompoundingLiquidity { token_a_amount: p.token_a_amount, token_b_amount: p.token_b_amount, liquidity: p.liquidity };
    assert_eq!(h.get_next_sqrt_price(0).unwrap(), p.sqrt_price);
}

fn quote_vectors(dir: &str) -> Value {
    use Mode::*;
    let (mack_disc, mack) = load(dir, MACK_USDC);
    let (sol_disc, sol) = load(dir, SOL_USDC);
    let mut notes = vec![];
    let mut out = vec![];
    // Mainnet pools as stored: OnlyB, flat base fee, dynamic fee on, fee version 0, layout V0.
    // Offsets are seconds after activation; the snapshots were taken about 1.4 days and 87 days in.
    let mack_t = 120_000;
    let sol_t = 7_536_000;
    let mut cs = sized_cases(&mack, mack_t);
    cs.extend(range_cases(mack_t));
    cs.push(case("before_activation", ExactIn, true, 1_000_000, false, -1));
    out.push(scenario("mack_usdc_only_b", &mack_disc, &mack, &cs, &mut notes));

    let mut cs = sized_cases(&sol, sol_t);
    cs.extend(range_cases(sol_t));
    out.push(scenario("sol_usdc_only_b", &sol_disc, &sol, &cs, &mut notes));

    // BothToken: fees on the output token in both directions.
    let mut p = sol;
    p.collect_fee_mode = 0;
    let mut cs = sized_cases(&p, sol_t);
    cs.extend(range_cases(sol_t));
    out.push(scenario("sol_usdc_both_token", &sol_disc, &p, &cs, &mut notes));

    // Layout V1 with tracked reserves, as the program writes after the first swap.
    let mut p = sol;
    p.update_layout_version_if_needed().unwrap();
    out.push(scenario("sol_usdc_layout_v1", &sol_disc, &p, &sized_cases(&p, sol_t), &mut notes));

    // Compounding: constant product, part of the fee stays in the pool as token B.
    for (name, bps) in [("mack_compounding_5000_bps", 5000u16), ("mack_compounding_0_bps", 0)] {
        let mut p = mack;
        to_compounding(&mut p, bps);
        let mut cs = sized_cases(&p, mack_t);
        cs.push(case("exact_out_all_of_a", ExactOut, false, p.token_a_amount, false, mack_t));
        cs.push(case("exact_in_large_b_to_a", ExactIn, false, p.token_b_amount * 50, false, mack_t));
        out.push(scenario(name, &mack_disc, &p, &cs, &mut notes));
    }

    // Time schedulers on fee version 1 (99% cap), quoted at several points in the schedule.
    for (name, mode, reduction) in [("time_linear", 0u8, 40_000_000u64), ("time_exponential", 1, 1_500)] {
        let mut p = sol;
        p.fee_version = 1;
        p.pool_fees.dynamic_fee.initialized = 0;
        set_time_scheduler(&mut p, 500_000_000, 10, 60, reduction, mode);
        let mut cs = vec![];
        for off in [0i64, 59, 60, 61, 150, 330, 599, 600, 10_000] {
            cs.extend(sized_cases(&p, off).into_iter().take(12).map(|mut c| {
                c.name = format!("t{off}_{}", c.name);
                c
            }));
        }
        cs.push(case("before_activation", ExactIn, true, 1_000_000, false, -1));
        out.push(scenario(name, &sol_disc, &p, &cs, &mut notes));
    }

    // Market cap schedulers: the fee falls as the price rises above init_sqrt_price.
    for (name, mode, reduction) in [("market_cap_linear", 3u8, 30_000_000u64), ("market_cap_exponential", 4, 800)] {
        // 5% above init passes all 10 steps of 50 bps; 151 bps above passes 3 (2 if the step
        // were 51); below init passes none.
        for (tag, init_ratio_num) in [("above_init", 9_500u128), ("partly_above_init", 9_851), ("below_init", 10_100)] {
            let mut p = sol;
            p.fee_version = 1;
            p.pool_fees.dynamic_fee.initialized = 0;
            p.pool_fees.init_sqrt_price = p.sqrt_price * init_ratio_num / 10_000;
            set_market_cap(&mut p, 400_000_000, 10, 50, 3_600, reduction, mode);
            let mut cs = vec![];
            for off in [0i64, 1_800, 3_600, 3_601] {
                cs.extend(sized_cases(&p, off).into_iter().take(12).map(|mut c| {
                    c.name = format!("t{off}_{}", c.name);
                    c
                }));
            }
            cs.push(case("t0_partial_fill_past_range_b_to_a", PartialFill, false, u64::MAX / 4, false, 0));
            out.push(scenario(&format!("{name}_{tag}"), &sol_disc, &p, &cs, &mut notes));
        }
    }

    // Rate limiter (OnlyB only): B to A inside the window pays more per reference_amount slice.
    for (name, fee_version, max_bps) in [("rate_limiter", 1u8, 9_000u32), ("rate_limiter_capped_v0", 0, 9_000)] {
        let mut p = mack;
        p.fee_version = fee_version;
        p.pool_fees.dynamic_fee.initialized = 0;
        let x0 = 1_000_000; // 1 USDC
        set_rate_limiter(&mut p, 10_000_000, 100, 600, max_bps, x0);
        let mut cs = vec![];
        for (off, tag) in [(0i64, "in_window"), (600, "window_end"), (601, "after_window")] {
            for (i, amt) in [x0 / 2, x0, x0 + 1, 3 * x0 + 12_345, 50 * x0, 88 * x0, 89 * x0 + 7, 500 * x0].iter().enumerate() {
                cs.push(case(&format!("{tag}_exact_in_b_to_a_{i}"), ExactIn, false, *amt, false, off));
                cs.push(case(&format!("{tag}_partial_fill_b_to_a_{i}"), PartialFill, false, *amt, i % 2 == 1, off));
            }
            let (a, _) = reserves(&p);
            for (i, out_amt) in [a / 1_000_000, a / 100_000, a / 20_000, a / 2_000, a / 500].iter().enumerate() {
                cs.push(case(&format!("{tag}_exact_out_b_to_a_{i}"), ExactOut, false, *out_amt, i % 2 == 0, off));
            }
            cs.push(case(&format!("{tag}_exact_in_a_to_b"), ExactIn, true, 1_000_000_000, false, off));
            cs.push(case(&format!("{tag}_exact_out_a_to_b"), ExactOut, true, 5 * x0, false, off));
        }
        out.push(scenario(name, &mack_disc, &p, &cs, &mut notes));
    }

    // Dynamic fee large enough to hit each fee version's cap.
    for (name, fee_version) in [("dynamic_fee_capped_v0", 0u8), ("dynamic_fee_capped_v1", 1)] {
        let mut p = sol;
        p.fee_version = fee_version;
        p.pool_fees.dynamic_fee.volatility_accumulator = 3_000_000;
        p.pool_fees.dynamic_fee.variable_fee_control = 20_000;
        out.push(scenario(name, &sol_disc, &p, &sized_cases(&p, sol_t), &mut notes));
    }

    // Dynamic fee on, swapped within the filter period, in the decay window, and after it:
    // the pre-swap reference update must not change this swap's fee.
    let mut p = mack;
    p.layout_version = 0;
    let last = p.pool_fees.dynamic_fee.last_update_timestamp as i64 - p.activation_point as i64;
    let mut cs = vec![];
    for (tag, off) in [("filter", last + 5), ("decay", last + 60), ("expired", last + 500)] {
        cs.push(case(&format!("{tag}_exact_in_b_to_a"), ExactIn, false, 50_000_000, false, off));
        cs.push(case(&format!("{tag}_exact_out_a_to_b"), ExactOut, true, 20_000_000, true, off));
    }
    out.push(scenario("dynamic_fee_clock", &mack_disc, &p, &cs, &mut notes));

    // Slot activation: the slot picks the period, not the timestamp.
    let mut p = sol;
    p.activation_type = 0;
    p.activation_point = 300_000_000;
    p.fee_version = 1;
    set_time_scheduler(&mut p, 300_000_000, 5, 100, 50_000_000, 0);
    let mut cs = vec![];
    for off in [0i64, 250, 1_000] {
        cs.push(case(&format!("t{off}_exact_in_a_to_b"), ExactIn, true, 1_000_000_000, false, off));
        cs.push(case(&format!("t{off}_exact_out_b_to_a"), ExactOut, false, 1_000_000_000, false, off));
    }
    cs.push(case("before_activation", ExactIn, true, 1_000_000, false, -1));
    out.push(scenario("slot_activation", &sol_disc, &p, &cs, &mut notes));

    // An exponential scheduler with zero reduction keeps the cliff fee exactly
    // (fee_math.rs returns early; the pow would lose a unit). Validation forbids it, so hand-made.
    let mut p = sol;
    p.fee_version = 1;
    set_time_scheduler(&mut p, 300_000_000, 10, 60, 0, 1);
    out.push(scenario("time_exponential_zero_reduction", &sol_disc, &p, &sized_cases(&p, 120), &mut notes));

    // All-zero rate limiter: valid, and never applied.
    let mut p = mack;
    set_rate_limiter(&mut p, 10_000_000, 0, 0, 0, 0);
    out.push(scenario("rate_limiter_zero", &mack_disc, &p, &sized_cases(&p, 0), &mut notes));

    // Rate limiter exact out whose fee-free input lands exactly on, just past, and far past the
    // input where the fee reaches max_fee_bps.
    let mut p = mack;
    p.fee_version = 1;
    p.pool_fees.dynamic_fee.initialized = 0;
    set_rate_limiter(&mut p, 10_000_000, 100, 600, 9_000, 1_000_000);
    let limiter: PodAlignedFeeRateLimiter = *bytemuck::from_bytes(&p.pool_fees.base_fee.base_fee_info.data);
    let (checked_ex, _, _) = limiter.get_checked_amounts().unwrap();
    let handler = p.get_liquidity_handler().unwrap();
    let input_for = |out: u64| handler.calculate_b_to_a_from_amount_out(out).unwrap().input_amount;
    // Smallest output whose curve input reaches checked_ex.
    let (mut lo, mut hi) = (1u64, p.token_a_amount.max(reserves(&p).0));
    while lo < hi {
        let mid = lo + (hi - lo) / 2;
        if input_for(mid) >= checked_ex { hi = mid } else { lo = mid + 1 }
    }
    let mut cs = vec![];
    for (tag, o) in [("below_checked", lo - 1), ("at_checked", lo), ("past_checked", lo + 1), ("far_past_checked", lo * 3)] {
        cs.push(case(&format!("{tag}_exact_out_b_to_a"), ExactOut, false, o, false, 0));
    }
    eprintln!("rate limiter: checked excluded {checked_ex}, curve input at {lo} is {}", input_for(lo));
    out.push(scenario("rate_limiter_checked_amounts", &mack_disc, &p, &cs, &mut notes));

    // Non-default protocol and referral shares, so a hard-coded 20% shows.
    let mut p = sol;
    p.pool_fees.protocol_fee_percent = 10;
    p.pool_fees.referral_fee_percent = 50;
    out.push(scenario("custom_fee_shares", &sol_disc, &p, &sized_cases(&p, sol_t), &mut notes));

    // Compounding pool still on layout V0: the program keeps its stored reserves.
    let mut p = mack;
    to_compounding(&mut p, 2_500);
    p.layout_version = 0;
    out.push(scenario("mack_compounding_layout_v0", &mack_disc, &p, &sized_cases(&p, mack_t), &mut notes));

    // Price already at a range end: a partial fill toward it takes nothing.
    for (name, at_max) in [("at_max_price", true), ("at_min_price", false)] {
        let mut p = sol;
        p.sqrt_price = if at_max { p.sqrt_max_price } else { p.sqrt_min_price };
        let cs = vec![
            case("partial_fill_toward_end", PartialFill, !at_max, 1_000_000, false, sol_t),
            case("exact_in_toward_end", ExactIn, !at_max, 1_000_000, false, sol_t),
            case("exact_in_away_from_end", ExactIn, at_max, 1_000_000, false, sol_t),
        ];
        out.push(scenario(name, &sol_disc, &p, &cs, &mut notes));
    }

    // The pool update after the swap fails, so the swap fails.
    let fail = |n: &str, a_to_b: bool| vec![case(n, ExactIn, a_to_b, 1_000_000_000, false, sol_t)];
    let mut p = sol;
    p.protocol_b_fee = u64::MAX;
    out.push(scenario("protocol_fee_overflow", &sol_disc, &p, &fail("exact_in_b_to_a", false), &mut notes));
    let mut p = sol;
    p.update_layout_version_if_needed().unwrap();
    p.token_a_amount = 10;
    out.push(scenario("reserve_underflow", &sol_disc, &p, &fail("exact_in_b_to_a", false), &mut notes));
    let mut p = sol;
    p.pool_fees.dynamic_fee.bin_step_u128 = 0;
    out.push(scenario("dynamic_fee_zero_bin_step", &sol_disc, &p, &fail("exact_in_a_to_b", true), &mut notes));
    let mut p = sol;
    p.pool_fees.dynamic_fee.sqrt_price_reference = 0;
    p.pool_fees.dynamic_fee.last_update_timestamp = p.activation_point + sol_t as u64;
    out.push(scenario("dynamic_fee_zero_reference", &sol_disc, &p, &fail("exact_in_a_to_b", true), &mut notes));
    // BothToken B to A charges token A, so it is protocol_a_fee that overflows.
    let mut p = sol;
    p.collect_fee_mode = 0;
    p.protocol_a_fee = u64::MAX;
    out.push(scenario("protocol_fee_a_overflow", &sol_disc, &p, &fail("exact_in_b_to_a", false), &mut notes));
    // A zero reference is replaced by the current price once the filter period has passed.
    let mut p = sol;
    p.pool_fees.dynamic_fee.sqrt_price_reference = 0;
    let later = p.pool_fees.dynamic_fee.last_update_timestamp as i64 - p.activation_point as i64 + 60;
    let cs = vec![case("exact_in_a_to_b", ExactIn, true, 1_000_000_000, false, later)];
    out.push(scenario("dynamic_fee_zero_reference_moved", &sol_disc, &p, &cs, &mut notes));
    let mut p = sol;
    p.liquidity = 0;
    out.push(scenario("zero_liquidity", &sol_disc, &p, &fail("exact_in_a_to_b", true), &mut notes));

    // States the program rejects.
    let bad = |f: &dyn Fn(&mut Pool)| {
        let mut p = sol;
        f(&mut p);
        p
    };
    let one = |n: &str| vec![case(n, ExactIn, true, 1_000_000_000, false, sol_t)];
    out.push(scenario("disabled", &sol_disc, &bad(&|p| p.pool_status = 1), &one("exact_in"), &mut notes));
    out.push(scenario("bad_fee_version", &sol_disc, &bad(&|p| p.fee_version = 2), &one("exact_in"), &mut notes));
    out.push(scenario("bad_base_fee_mode", &sol_disc, &bad(&|p| p.pool_fees.base_fee.base_fee_info.data[8] = 5), &one("exact_in"), &mut notes));

    json!({
        "generator": "goldengen quote: cp-amm 0.2.5 (5398b5c) swap path, cross-checked against its rust-sdk",
        "fixtures": "rust-sdk/fixtures (mainnet MACK/USDC and SOL/USDC pools) and modified copies",
        "notes": notes,
        "scenarios": out,
    })
}

fn codec_vectors() -> Value {
    let mut v = vec![];
    let mut push = |name: &str, pod: &[u8], borsh: [u8; 27], fields: Value| {
        // The program's own 27-to-32 conversion must give back the pod bytes.
        let info = base_fee_parameters_to_base_fee_info(&BaseFeeParameters { data: borsh }).unwrap();
        assert_eq!(&info.data[..], pod, "{name}");
        v.push(json!({ "name": name, "pod_aligned": hex(pod), "borsh": hex(&borsh), "fields": fields }));
    };
    for (name, mode) in [("time_scheduler_linear", 0u8), ("time_scheduler_exponential", 1)] {
        let s = PodAlignedFeeTimeScheduler {
            cliff_fee_numerator: 500_000_000, base_fee_mode: mode, number_of_period: 300,
            period_frequency: 0x0102_0304_0506_0708, reduction_factor: 1_234_567, ..Default::default()
        };
        push(name, bytemuck::bytes_of(&s), s.to_borsh_bytes().unwrap(), json!({
            "cliff_fee_numerator": s.cliff_fee_numerator, "base_fee_mode": mode, "number_of_period": s.number_of_period,
            "period_frequency": s.period_frequency, "reduction_factor": s.reduction_factor,
        }));
    }
    let s = PodAlignedFeeRateLimiter {
        cliff_fee_numerator: 10_000_000, base_fee_mode: 2, fee_increment_bps: 0x0a0b,
        max_limiter_duration: 0x0102_0304, max_fee_bps: 9_000, reference_amount: 0x1122_3344_5566_7788, ..Default::default()
    };
    push("rate_limiter", bytemuck::bytes_of(&s), s.to_borsh_bytes().unwrap(), json!({
        "cliff_fee_numerator": s.cliff_fee_numerator, "base_fee_mode": 2, "fee_increment_bps": s.fee_increment_bps,
        "max_limiter_duration": s.max_limiter_duration, "max_fee_bps": s.max_fee_bps, "reference_amount": s.reference_amount,
    }));
    for (name, mode) in [("market_cap_scheduler_linear", 3u8), ("market_cap_scheduler_exponential", 4)] {
        let s = PodAlignedFeeMarketCapScheduler {
            cliff_fee_numerator: 400_000_000, base_fee_mode: mode, number_of_period: 0x0203,
            sqrt_price_step_bps: 0x0405_0607, scheduler_expiration_duration: 0x0809_0a0b,
            reduction_factor: 0x0c0d_0e0f_1011_1213, ..Default::default()
        };
        push(name, bytemuck::bytes_of(&s), s.to_borsh_bytes().unwrap(), json!({
            "cliff_fee_numerator": s.cliff_fee_numerator, "base_fee_mode": mode, "number_of_period": s.number_of_period,
            "sqrt_price_step_bps": s.sqrt_price_step_bps, "scheduler_expiration_duration": s.scheduler_expiration_duration,
            "reduction_factor": s.reduction_factor,
        }));
    }
    json!({ "generator": "goldengen codec: cp-amm 0.2.5 (5398b5c) base fee structs", "vectors": v })
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let (v, out) = match (args.get(1).map(String::as_str), args.len()) {
        (Some("quote"), 4) => (quote_vectors(&args[2]), &args[3]),
        (Some("codec"), 3) => (codec_vectors(), &args[2]),
        _ => panic!("usage: goldengen quote <fixtures dir> <out.json> | goldengen codec <out.json>"),
    };
    std::fs::write(out, serde_json::to_string_pretty(&v).unwrap() + "\n").unwrap();
}
