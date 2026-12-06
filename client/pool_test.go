package client

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"testing"

	bin "github.com/gagliardetto/binary"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

// TestWireTypesMatchGenerated fails when a regenerated client changes a field the wire copies mirror.
func TestWireTypesMatchGenerated(t *testing.T) {
	pairs := []struct{ wire, gen any }{
		{poolFeeParametersWire{}, cp_amm.PoolFeeParameters{}},
		{initializeCustomizablePoolWire{}, cp_amm.InitializeCustomizablePoolParameters{}},
	}
	for _, p := range pairs {
		w, g := reflect.TypeOf(p.wire), reflect.TypeOf(p.gen)
		if w.NumField() != g.NumField() {
			t.Fatalf("%s has %d fields, %s has %d", w, w.NumField(), g, g.NumField())
		}
		for i := range w.NumField() {
			wf, gf := w.Field(i), g.Field(i)
			if wf.Name != gf.Name {
				t.Errorf("%s field %d: %s, generated %s", w, i, wf.Name, gf.Name)
			}
			// PoolFees is the nested wire copy, checked as its own pair above.
			if wf.Name != "PoolFees" && wf.Type != gf.Type {
				t.Errorf("%s.%s: %s, generated %s", w, wf.Name, wf.Type, gf.Type)
			}
		}
	}
}

// TestInitializeCustomizablePoolEncoding checks the Borsh layout byte by byte, including both option fields.
func TestInitializeCustomizablePoolEncoding(t *testing.T) {
	args := initializeCustomizablePoolWire{
		PoolFees:        poolFeeParametersWire{CompoundingFeeBps: 0x0102},
		SqrtMinPrice:    bin.Uint128{Lo: 1},
		SqrtMaxPrice:    bin.Uint128{Lo: 2},
		HasAlphaVault:   true,
		Liquidity:       bin.Uint128{Lo: 3, Hi: 4},
		SqrtPrice:       bin.Uint128{Lo: 5},
		ActivationType:  1,
		CollectFeeMode:  2,
		ActivationPoint: nil,
	}
	args.PoolFees.BaseFee.Data[0] = 0xAA

	var want bytes.Buffer
	want.Write(cp_amm.InitializeCustomizablePoolDiscriminator)
	want.Write(args.PoolFees.BaseFee.Data[:])
	want.Write([]byte{0x02, 0x01, 0}) // compounding bps, padding
	want.WriteByte(0)                 // DynamicFee: None
	for _, x := range []bin.Uint128{args.SqrtMinPrice, args.SqrtMaxPrice} {
		want.Write(u128le(x))
	}
	want.WriteByte(1) // has alpha vault
	want.Write(u128le(args.Liquidity))
	want.Write(u128le(args.SqrtPrice))
	want.Write([]byte{1, 2})
	want.WriteByte(0) // ActivationPoint: None

	got, err := encodeInitializeCustomizablePool(args)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("nil options:\n got %x\nwant %x", got, want.Bytes())
	}

	// Set both options: each becomes 1 then its value.
	point := uint64(0x0807060504030201)
	args.ActivationPoint = &point
	df := &cp_amm.DynamicFeeParameters{BinStep: 1, BinStepU128: bin.Uint128{Lo: 2}, FilterPeriod: 3, DecayPeriod: 4, ReductionFactor: 5, MaxVolatilityAccumulator: 6, VariableFeeControl: 7}
	args.PoolFees.DynamicFee = df
	got, err = encodeInitializeCustomizablePool(args)
	if err != nil {
		t.Fatal(err)
	}
	dfBytes := []byte{1, 1, 0}
	dfBytes = append(dfBytes, u128le(df.BinStepU128)...)
	dfBytes = append(dfBytes, 3, 0, 4, 0, 5, 0, 6, 0, 0, 0, 7, 0, 0, 0)
	w := want.Bytes()
	dfAt := 8 + 27 + 3
	wantSet := append(append(append([]byte{}, w[:dfAt]...), dfBytes...), w[dfAt+1:len(w)-1]...)
	wantSet = append(wantSet, 1, 1, 2, 3, 4, 5, 6, 7, 8)
	if !bytes.Equal(got, wantSet) {
		t.Fatalf("set options:\n got %x\nwant %x", got, wantSet)
	}
}

func u128le(x bin.Uint128) []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint64(b, x.Lo)
	binary.LittleEndian.PutUint64(b[8:], x.Hi)
	return b
}
