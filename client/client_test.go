package client

import (
	"testing"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	cp_amm "github.com/MeteoraAg/damm-v2-go/clients/go"
)

func TestNewDammClientRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "localhost:8899", "ws://127.0.0.1:8900", "http://"} {
		if _, err := NewDammClient(u); err == nil {
			t.Errorf("NewDammClient(%q) = nil error", u)
		}
	}
	if _, err := NewDammClient("http://127.0.0.1:8899"); err != nil {
		t.Fatal(err)
	}
}

func TestCustomizablePoolAddressIgnoresOrder(t *testing.T) {
	a, b := solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()
	ab, err := CustomizablePoolAddress(a, b)
	if err != nil {
		t.Fatal(err)
	}
	ba, err := CustomizablePoolAddress(b, a)
	if err != nil {
		t.Fatal(err)
	}
	if !ab.Equals(ba) {
		t.Fatalf("%s != %s", ab, ba)
	}
}

func TestDecodeOwnedChecksOwnerAndDiscriminator(t *testing.T) {
	var pos cp_amm.Position
	if err := decodeOwned(&rpc.Account{Owner: solana.SystemProgramID, Data: rpc.DataBytesOrJSONFromBytes(make([]byte, 600))}, &pos); err == nil {
		t.Error("account owned by the system program decoded")
	}
	if err := decodeOwned(&rpc.Account{Owner: cp_amm.ProgramID, Data: rpc.DataBytesOrJSONFromBytes(make([]byte, 600))}, &pos); err == nil {
		t.Error("account with a zero discriminator decoded")
	}
}
