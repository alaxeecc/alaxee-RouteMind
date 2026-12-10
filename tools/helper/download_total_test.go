package main

import (
	"context"
	"testing"
	"time"
)

func TestDownloadTotalRejectsUnknownOrInvalidValues(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"downloadTotal":null}`,
		`{"downloadTotal":"0"}`,
		`{"downloadTotal":-1}`,
	} {
		t.Run(body, func(t *testing.T) {
			ctl := activityCtl(func(int32) (string, error) { return body, nil })
			if n, err := ctl.DownloadTotal(); err == nil {
				t.Fatalf("invalid download total accepted as %d", n)
			}
		})
	}
}

func TestTrafficRateDoesNotTreatUnknownDownloadTotalAsIdle(t *testing.T) {
	e := testEngine(t, time.Now())
	e.ctl = activityCtl(func(int32) (string, error) { return `{}`, nil })

	rate, total, err := e.trafficRate(context.Background())
	if err == nil || rate != 0 || total != 0 {
		t.Fatalf("unknown download total must fail closed: rate=%v total=%d err=%v", rate, total, err)
	}
}

func TestDownloadTotalAcceptsZero(t *testing.T) {
	ctl := activityCtl(func(int32) (string, error) { return `{"downloadTotal":0}`, nil })
	if got, err := ctl.DownloadTotal(); err != nil || got != 0 {
		t.Fatalf("zero is a valid count: got %d, err %v", got, err)
	}
}
