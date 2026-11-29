package billing

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestMySQLReservationReleaseDoesNotLockSettledHistory(t *testing.T) {
	f := newAdjustmentMySQLFixture(t)
	at := now().Add(-48 * time.Hour)
	history := make([]row, 4096)
	for i := range history {
		from := at.Add(time.Duration(i) * time.Second)
		history[i] = row{"session_id": 1, "account_id": 1, "from_at": from, "to_at": from.Add(time.Second),
			"expected_pt": "1", "settled_pt": "1", "status": "settled", "settled_at": from.Add(time.Second), "calculation_snapshot": `{}`}
	}
	if err := f.db.Table("usage_charges").CreateInBatches(history, 250).Error; err != nil {
		t.Fatal(err)
	}
	resetTransaction(t, f, func(db *gorm.DB, ac row) error {
		bucket, err := grant(db, ac, "admin", "charge-lock-funds", dec("3"), at, nil, 1)
		if err != nil {
			return err
		}
		return failedBillingReservation(db, bucket, 1, "3", "charge-lock-held", at)
	})
	unpaid := make([]any, 0, 2)
	for i := range 2 {
		charge, err := failedBillingCharge(f.db, 1, "1", at.Add(time.Duration(len(history)+i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		unpaid = append(unpaid, charge["id"])
	}
	if err := f.db.Transaction(func(db *gorm.DB) error {
		if _, err := account(db, 2); err != nil {
			return err
		}
		if err := releaseReservations(db, row{"id": 1}, now()); err != nil {
			return err
		}
		return f.db.Transaction(func(other *gorm.DB) error {
			var unlocked []uint64
			err := other.Table("usage_charges").Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
				Where("id IN ?", unpaid).Pluck("id", &unlocked).Error
			if err == nil && len(unlocked) != 1 {
				t.Errorf("expected one unpaid charge to remain unlocked, got %v", unlocked)
			}
			return err
		})
	}); err != nil {
		t.Fatalf("reservation check locked more than the first unpaid charge: %v", err)
	}
	if n := f.count(t, "credit_reservations", "session_id=1 AND status='held' AND released_pt=0"); n != 1 {
		t.Fatalf("unpaid charges must retain the reservation, got %d", n)
	}
	if err := f.db.Exec("UPDATE usage_charges SET status='settled', settled_pt=expected_pt, settled_at=to_at WHERE session_id=1 AND status='pending'").Error; err != nil {
		t.Fatal(err)
	}

	// Leave the release transaction open. A settled row from the same session
	// must remain independently writable, rather than being locked by the scan.
	writer := f.db.Begin()
	if writer.Error != nil {
		t.Fatal(writer.Error)
	}
	defer writer.Rollback()
	if _, err := account(writer, 2); err != nil {
		t.Fatal(err)
	}
	if err := releaseReservations(writer, row{"id": 1}, now()); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(f.ctx, 3*time.Second)
	defer stop()
	if err := f.db.WithContext(ctx).Exec("UPDATE usage_charges SET calculation_snapshot=JSON_OBJECT('verified', TRUE) WHERE session_id=1 AND from_at=?", at).Error; err != nil {
		t.Fatalf("reservation release locked unrelated settled history: %v", err)
	}
	if err := writer.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, "credit_reservations", "session_id=1 AND status='released' AND released_pt=3"); n != 1 {
		t.Fatalf("expected the reservation to be released once, got %d", n)
	}
}

func TestMySQLNewChargeCannotUseReservationOwedToOlderSessionCharge(t *testing.T) {
	db, ac, at := debtRetryFixture(t)
	for _, query := range []string{
		"UPDATE usage_charges SET session_id=2 WHERE id=1",
		"INSERT INTO credit_buckets(id,account_id,granted_pt,remaining_pt,reserved_pt,valid_from) VALUES(1,1,3,3,3,'2026-11-01')",
		"INSERT INTO credit_reservations(id,account_id,session_id,bucket_id,reserved_pt,settled_pt,released_pt,status) VALUES(1,1,2,1,3,0,0,'held')",
	} {
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := payCharge(db, ac, row{"id": 2}, debtRow(t, db, "usage_charges", 2), at); err != nil {
		t.Fatal(err)
	}
	if charge := debtRow(t, db, "usage_charges", 2); !dec(charge["settled_pt"]).IsZero() {
		t.Fatalf("newer charge consumed the reservation: %+v", charge)
	}
	if err := payCharge(db, ac, row{"id": 2}, debtRow(t, db, "usage_charges", 1), at); err != nil {
		t.Fatal(err)
	}
	if charge := debtRow(t, db, "usage_charges", 1); !dec(charge["settled_pt"]).Equal(dec("3")) {
		t.Fatalf("older charge could not use its reservation: %+v", charge)
	}
}
