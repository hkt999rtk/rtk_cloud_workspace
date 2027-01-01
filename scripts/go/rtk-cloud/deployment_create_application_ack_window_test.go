package main

import (
	"strings"
	"testing"
	"time"
)

func TestProductACKExecutionWindow(t *testing.T) {
	now := time.Date(2027, 1, 1, 15, 3, 35, 0, time.UTC)
	until := now.Add(defaultCompleteDeploymentTimeout)
	for _, phase := range []string{"enrollment", "pending-cleanup", "completed-cleanup"} {
		t.Run(phase, func(t *testing.T) {
			r := &createApplicationResume{products: &applicationProducts{}, ackWindow: defaultCompleteDeploymentTimeout}
			if phase != "enrollment" {
				r.products.ackReview = "review"
				r.products.cleanupDone = phase == "completed-cleanup"
				r.recordedACK = &applicationRecordedACK{}
				r.recordedACK.Intent.SessionID = "selected"
				r.recordedACK.State.Session = "selected"
				r.productExpires = until.Add(time.Hour)
			}
			set := func(v time.Time) {
				if r.recordedACK != nil {
					r.recordedACK.State.Expires = v
				} else {
					r.productExpires = v
				}
			}
			for _, tc := range []struct {
				expiry time.Time
				code   string
			}{
				{time.Time{}, "identity"}, {now, "expired"}, {now.Add(335 * time.Second), "window"}, {until, "window"}, {until.Add(time.Second), ""}} {
				set(tc.expiry)
				err := r.checkACKWindow(now)
				if tc.code == "" && err != nil || tc.code != "" && (err == nil || !strings.Contains(err.Error(), "renewal."+tc.code)) {
					t.Fatal(tc, err)
				}
			}
			if r.checkACKWindow(now.Add(time.Minute)) == nil {
				t.Fatal("stale preflight window accepted")
			}
			r.ackDeadline = until
			if err := r.checkACKWindow(now.Add(time.Minute)); err != nil {
				t.Fatal("execution changed its admission clock", err)
			}
			set(until.Add(-time.Second))
			if r.checkACKWindow(now.Add(time.Minute)) == nil {
				t.Fatal("grant does not cover admitted execution")
			}
			if r.recordedACK != nil {
				r.recordedACK.State.Session = "foreign"
				if err := r.checkACKWindow(now); err == nil || !strings.Contains(err.Error(), "renewal.identity") {
					t.Fatal("foreign session", err)
				}
			}
		})
	}
}
