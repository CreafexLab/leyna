//go:build windows

package daemon

import (
	"context"
	"io"
	"time"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
)

// Options controls a daemon run.
type Options struct {
	Once bool
	Log  io.Writer
}

// Report is the status socket response.
type Report struct {
	Bindings []BindingStatus `json:"bindings"`
}

// BindingStatus is the nonsecret status of one binding.
type BindingStatus struct {
	ID             string      `json:"id"`
	Phase          string      `json:"phase"`
	Desired        string      `json:"desired,omitempty"`
	Written        string      `json:"written,omitempty"`
	LastHealthy    string      `json:"lastHealthy,omitempty"`
	FailedRevision string      `json:"failedRevision,omitempty"`
	LastPoll       time.Time   `json:"lastPoll"`
	LastChange     time.Time   `json:"lastChange"`
	RestartTook    string      `json:"restartTook,omitempty"`
	Error          *errs.Error `json:"error,omitempty"`
	HeadPolls      int64       `json:"headPolls"`
	PayloadReads   int64       `json:"payloadReads"`
}

var errUnsupported = errs.New(errs.Unsupported, "the Leyna production daemon is supported on Linux only")

// Run is unsupported on Windows.
func Run(_ context.Context, _ *config.Daemon, _ Options) error {
	return errUnsupported
}

// QueryStatus is unsupported on Windows.
func QueryStatus(_ context.Context, _ string) (Report, error) {
	return Report{}, errUnsupported
}

// RequestRetry is unsupported on Windows.
func RequestRetry(_ context.Context, _, _ string) error {
	return errUnsupported
}
