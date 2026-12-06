// Package testvalidator runs a local solana-test-validator for tests. It loads
// the DAMM v2 program binary from testdata and never connects to devnet or mainnet.
package testvalidator

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

const (
	dammProgramID = "cpamdpZCGKUy5JxQXB4dcpGPiikHawvSWAd6mEn1sGG"

	startTimeout   = 60 * time.Second
	stopTimeout    = 10 * time.Second
	confirmTimeout = 30 * time.Second
)

// Validator is a running local validator with a funded payer.
type Validator struct {
	// RPC is a client for the validator's JSON-RPC endpoint.
	RPC *rpc.Client
	// URL is the validator's JSON-RPC address on 127.0.0.1.
	URL string
	// Payer holds the genesis SOL supply, so it can pay for anything a test sends.
	Payer solana.PrivateKey
}

// Start launches solana-test-validator with the DAMM v2 program on
// a fresh ledger, waits until it is healthy, and stops it when the test ends.
// It fails the test if the validator binary is missing or does not start.
// accountDirs name folders under testdata, or absolute paths, whose JSON account dumps are
// loaded at genesis.
func Start(t testing.TB, accountDirs ...string) *Validator {
	t.Helper()

	bin, err := exec.LookPath("solana-test-validator")
	if err != nil {
		t.Fatalf("solana-test-validator not found on PATH: %v", err)
	}
	payer, err := solana.NewRandomPrivateKey()
	if err != nil {
		t.Fatalf("new payer key: %v", err)
	}

	ledger := t.TempDir()
	programs := programsDir()
	rpcPort := freePortPair(t)
	args := []string{
		"--ledger", ledger,
		"--reset",
		"--quiet",
		"--bind-address", "127.0.0.1",
		"--rpc-port", strconv.Itoa(rpcPort),
		"--faucet-port", strconv.Itoa(freePort(t)),
		"--gossip-port", strconv.Itoa(freePort(t)),
		"--mint", payer.PublicKey().String(),
		"--bpf-program", dammProgramID, filepath.Join(programs, "cp_amm.so"),
	}
	for _, d := range accountDirs {
		if !filepath.IsAbs(d) {
			d = filepath.Join(programs, d)
		}
		args = append(args, "--account-dir", d)
	}

	logPath := filepath.Join(ledger, "test-validator-output.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create validator log: %v", err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("start solana-test-validator: %v", err)
	}
	// Closed when the process exits, so any number of waiters can see it.
	exited := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()

	// Registered after t.TempDir, so it runs before the ledger is deleted.
	t.Cleanup(func() {
		// SIGTERM, not SIGINT: the validator can ignore SIGINT for several seconds.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(stopTimeout):
			_ = cmd.Process.Kill()
			<-exited
		}
		logFile.Close()
	})

	url := fmt.Sprintf("http://127.0.0.1:%d", rpcPort)
	v := &Validator{RPC: rpc.New(url), URL: url, Payer: payer}
	if err := v.waitHealthy(exited, &exitErr); err != nil {
		t.Fatalf("%v\nvalidator output (%s):\n%s", err, logPath, readTail(logPath))
	}
	if err := v.checkReady(); err != nil {
		t.Fatal(err)
	}
	return v
}

// waitHealthy polls until the validator reports ok and has passed slot 0, it
// exits, or startTimeout passes. Programs loaded at genesis (slot 0) can only
// be invoked from slot 1; earlier transactions fail with "Program is not deployed".
func (v *Validator) waitHealthy(exited <-chan struct{}, exitErr *error) error {
	deadline := time.Now().Add(startTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			return fmt.Errorf("solana-test-validator exited during startup: %v", *exitErr)
		case <-time.After(250 * time.Millisecond):
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		health, err := v.RPC.GetHealth(ctx)
		var slot uint64
		if err == nil && health == rpc.HealthOk {
			slot, err = v.RPC.GetSlot(ctx, rpc.CommitmentConfirmed)
		}
		cancel()
		if err == nil && health == rpc.HealthOk && slot >= 1 {
			return nil
		}
	}
	return fmt.Errorf("solana-test-validator not healthy after %s", startTimeout)
}

// checkReady confirms the payer is funded and the program is deployed.
func (v *Validator) checkReady() error {
	ctx := context.Background()
	bal, err := v.RPC.GetBalance(ctx, v.Payer.PublicKey(), rpc.CommitmentConfirmed)
	if err != nil {
		return fmt.Errorf("payer balance: %w", err)
	}
	if bal.Value == 0 {
		return fmt.Errorf("payer %s has no SOL", v.Payer.PublicKey())
	}
	acc, err := v.RPC.GetAccountInfo(ctx, solana.MustPublicKeyFromBase58(dammProgramID))
	if err != nil {
		return fmt.Errorf("program %s: %w", dammProgramID, err)
	}
	if !acc.Value.Executable {
		return fmt.Errorf("program %s is not executable", dammProgramID)
	}
	return nil
}

// Send builds one transaction from ixs with the first signer as fee payer,
// signs it with every signer, sends it and waits until it is confirmed. It
// returns an error if the transaction fails or is not confirmed in time.
func (v *Validator) Send(ctx context.Context, ixs []solana.Instruction, signers ...solana.PrivateKey) (solana.Signature, error) {
	if len(signers) == 0 {
		return solana.Signature{}, fmt.Errorf("no signers")
	}
	bh, err := v.RPC.GetLatestBlockhash(ctx, rpc.CommitmentConfirmed)
	if err != nil {
		return solana.Signature{}, fmt.Errorf("latest blockhash: %w", err)
	}
	tx, err := solana.NewTransaction(ixs, bh.Value.Blockhash, solana.TransactionPayer(signers[0].PublicKey()))
	if err != nil {
		return solana.Signature{}, fmt.Errorf("build transaction: %w", err)
	}
	if _, err := tx.Sign(func(key solana.PublicKey) *solana.PrivateKey {
		for i := range signers {
			if signers[i].PublicKey().Equals(key) {
				return &signers[i]
			}
		}
		return nil
	}); err != nil {
		return solana.Signature{}, fmt.Errorf("sign transaction: %w", err)
	}

	// Preflight simulates the transaction first, so a failing one returns
	// its program logs here instead of landing on chain.
	sig, err := v.RPC.SendTransactionWithOpts(ctx, tx, rpc.TransactionOpts{PreflightCommitment: rpc.CommitmentConfirmed})
	if err != nil {
		return solana.Signature{}, fmt.Errorf("send transaction: %w", err)
	}
	return sig, v.waitConfirmed(ctx, sig)
}

// waitConfirmed polls the signature status until it reaches confirmed
// commitment, ctx is done, or confirmTimeout passes.
func (v *Validator) waitConfirmed(ctx context.Context, sig solana.Signature) error {
	deadline := time.Now().Add(confirmTimeout)
	for time.Now().Before(deadline) {
		res, err := v.RPC.GetSignatureStatuses(ctx, false, sig)
		if err == nil && len(res.Value) == 1 && res.Value[0] != nil {
			st := res.Value[0]
			if st.Err != nil {
				return fmt.Errorf("transaction %s failed: %v", sig, st.Err)
			}
			if st.ConfirmationStatus == rpc.ConfirmationStatusConfirmed ||
				st.ConfirmationStatus == rpc.ConfirmationStatusFinalized {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("transaction %s not confirmed after %s", sig, confirmTimeout)
}

// programsDir returns the testdata folder next to this source file, so tests
// in any package find the binary.
func programsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata")
}

// freePort asks the OS for an unused TCP port on 127.0.0.1.
func freePort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// freePortPair returns a free port p where p+1 is also free: the validator
// serves JSON-RPC on p and its websocket on p+1.
func freePortPair(t testing.TB) int {
	t.Helper()
	for range 20 {
		p := freePort(t)
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p+1))
		if err == nil {
			l.Close()
			return p
		}
	}
	t.Fatal("no free port pair for JSON-RPC and websocket")
	return 0
}

// readTail returns the last 4 KiB of the file at path, for error messages.
func readTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(b) > 4096 {
		b = b[len(b)-4096:]
	}
	return string(b)
}
