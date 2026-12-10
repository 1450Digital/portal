package relay_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/mohamed-aalabou/portal/internal/vaultlog"
)

func TestReceiptRules(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := newFleet(t, ctx, open())
	head := func(seq uint64) vaultlog.Head {
		return vaultlog.Head{Seq: seq, Hash: bytes.Repeat([]byte{byte(seq)}, 32)}
	}

	if err := f.mac.c.PutReceipt(ctx, vaultlog.SignReceipt(f.mac.keys, f.vaultID, head(3), time.Now())); err != nil {
		t.Fatal(err)
	}
	// Receipts never go backwards.
	if err := f.mac.c.PutReceipt(ctx, vaultlog.SignReceipt(f.mac.keys, f.vaultID, head(2), time.Now())); apiStatus(err) != http.StatusConflict {
		t.Fatalf("older receipt: %v", err)
	}
	// A device can't publish a receipt for another device.
	if err := f.vps.c.PutReceipt(ctx, vaultlog.SignReceipt(f.mac.keys, f.vaultID, head(5), time.Now())); apiStatus(err) != http.StatusForbidden {
		t.Fatalf("receipt for another device: %v", err)
	}
	// Nor a badly signed one.
	bad := vaultlog.SignReceipt(f.vps.keys, f.vaultID, head(4), time.Now())
	bad.Seq = 9
	if err := f.vps.c.PutReceipt(ctx, bad); apiStatus(err) != http.StatusBadRequest {
		t.Fatalf("bad signature: %v", err)
	}
	f.vps.c.PutReceipt(ctx, vaultlog.SignReceipt(f.vps.keys, f.vaultID, head(4), time.Now()))
	rs, err := f.vps.c.Receipts(ctx, f.vaultID)
	if err != nil || len(rs) != 2 {
		t.Fatalf("receipts: %v %v", rs, err)
	}
	for _, r := range rs {
		if err := vaultlog.VerifyReceipt(&r, f.vaultID, f.vps.chain); err != nil {
			t.Fatalf("stored receipt doesn't verify: %v", err)
		}
	}
}
