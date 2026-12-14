//go:build unix

package daemon

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

// Phases reported by status.
const (
	PhaseStarting    = "starting"
	PhaseHealthy     = "healthy"
	PhaseStale       = "stale"
	PhaseError       = "error"
	PhaseHeld        = "held"
	PhaseDeploying   = "deploying"
	PhaseUnpublished = "unpublished"
)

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

type worker struct {
	b      config.Binding
	ref    provider.Ref
	policy bundle.Policy
	m      provider.Reader
	rs     Restarter
	dir    *runtimeDir
	store  stateStore
	every  time.Duration
	log    io.Writer

	mu     sync.Mutex
	st     State
	status BindingStatus
	retry  chan struct{}
	failN  int
	// cache keeps validated bundles in daemon memory for rollback, keyed by
	// version. Never persisted.
	cache map[string]bundle.Bundle
}

func (w *worker) logf(format string, a ...any) {
	fmt.Fprintf(w.log, "leyna-daemon: binding=%s "+format+"\n", append([]any{w.b.ID}, a...)...)
}

func (w *worker) setPhase(phase string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.Phase = phase
	if err != nil {
		w.status.Error = errs.Sanitize(err)
	} else {
		w.status.Error = nil
	}
	w.syncStatusLocked()
}

func (w *worker) syncStatusLocked() {
	w.status.ID = w.b.ID
	w.status.Desired = w.st.Desired
	w.status.Written = w.st.Written
	w.status.LastHealthy = w.st.LastHealthy
	w.status.FailedRevision = w.st.FailedRevision
}

func (w *worker) snapshot() BindingStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *worker) save() error {
	w.mu.Lock()
	st := w.st
	w.syncStatusLocked()
	w.mu.Unlock()
	if err := w.store.save(st); err != nil {
		w.logf("cannot persist state: %s", errs.Sanitize(err).Message)
		return err
	}
	return nil
}

// clearHold is called by an authorized retry request.
func (w *worker) clearHold() {
	w.mu.Lock()
	w.st.FailedRevision = ""
	w.mu.Unlock()
	_ = w.save()
	select {
	case w.retry <- struct{}{}:
	default:
	}
}

// loop runs reconciliation until ctx ends.
func (w *worker) loop(ctx context.Context, ready func()) {
	first := true
	for {
		err := w.reconcile(ctx)
		if first {
			ready()
			first = false
		}
		delay := w.nextDelay(err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		case <-w.retry:
		}
	}
}

// nextDelay is the poll interval with ±10% jitter, or bounded exponential
// backoff after failures (capped at 10 minutes).
func (w *worker) nextDelay(err error) time.Duration {
	base := w.every
	if err != nil {
		w.failN++
		n := w.failN
		if n > 6 {
			n = 6
		}
		base = w.every / 4 << n
		if base > 10*time.Minute {
			base = 10 * time.Minute
		}
		if base < 5*time.Second {
			base = 5 * time.Second
		}
	} else {
		w.failN = 0
	}
	j := time.Duration(rand.Int64N(int64(base)/5+1)) - base/10
	return base + j
}

// reconcile performs one serialized reconciliation of the binding.
func (w *worker) reconcile(ctx context.Context) error {
	// Resume an interrupted rollout first.
	if w.st.Pending != nil {
		if err := w.resume(ctx); err != nil {
			return err
		}
	}
	head, err := w.m.Head(ctx, w.ref)
	w.mu.Lock()
	w.status.LastPoll = time.Now().UTC()
	w.status.HeadPolls++
	w.mu.Unlock()
	if err != nil {
		w.setPhase(PhaseStale, err)
		w.logf("poll failed (%s); keeping the last healthy file and running app", errs.CategoryOf(err))
		return err
	}
	if !head.Published() {
		err := errs.New(errs.NotPublished, "the secret has no published revision")
		w.setPhase(PhaseUnpublished, err)
		return err
	}
	w.mu.Lock()
	changed := w.st.Desired != head.Version
	w.st.Desired = head.Version
	w.mu.Unlock()
	if changed {
		w.mu.Lock()
		w.status.LastChange = time.Now().UTC()
		w.mu.Unlock()
		_ = w.save()
	}
	data, exists, err := w.dir.read()
	if err != nil {
		w.setPhase(PhaseError, err)
		return err
	}
	fileDigest := ""
	if exists {
		fileDigest = digestOf(data)
	}
	if w.st.FailedRevision == head.Version {
		// A revision provisioned into an empty directory has nothing to roll
		// back to, so its file stays in place. If the application later comes
		// up healthy on it (for example it was deployed after the daemon
		// started), accept it without restarting anything.
		if exists && w.st.Written == head.Version && fileDigest == w.st.WrittenDigest {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			ok := w.rs.Healthy(pctx) == nil
			cancel()
			if ok {
				w.markHealthy(head.Version, fileDigest)
				return nil
			}
		}
		w.setPhase(PhaseHeld, errs.Newf(errs.Validation, "revision %s failed earlier; waiting for a new publication or leyna retry", head.Version))
		return nil
	}
	// Unchanged binding: metadata poll only, no payload fetch.
	if exists && w.st.Written == head.Version && fileDigest == w.st.WrittenDigest {
		if w.st.LastHealthy == head.Version {
			w.setPhase(PhaseHealthy, nil)
		}
		return nil
	}
	b, err := w.fetch(ctx, head.Version)
	if err != nil {
		if errs.Is(err, errs.Validation) || errs.Is(err, errs.Limit) {
			w.mu.Lock()
			w.st.FailedRevision = head.Version
			w.mu.Unlock()
			_ = w.save()
			w.logf("revision %s failed validation; keeping the last healthy file", head.Version)
			w.setPhase(PhaseHeld, err)
			return nil
		}
		w.setPhase(PhaseStale, err)
		return err
	}
	content := b.Marshal()
	digest := digestOf(content)
	if exists && fileDigest == digest {
		// Identical content (e.g. a restore of the same values): record it,
		// never restart a healthy app for identical content.
		w.mu.Lock()
		w.st.Written, w.st.WrittenDigest = head.Version, digest
		if w.st.LastHealthyDigest == digest || w.st.LastHealthy == "" {
			w.st.LastHealthy, w.st.LastHealthyDigest = head.Version, digest
		}
		w.mu.Unlock()
		_ = w.save()
		w.setPhase(PhaseHealthy, nil)
		return nil
	}
	provision := !exists && (w.st.LastHealthy == "" || w.st.LastHealthyDigest == digest)
	if provision {
		return w.provision(ctx, head.Version, content, digest)
	}
	return w.update(ctx, head.Version, b, content, digest)
}

// fetch reads and fully validates an exact revision.
func (w *worker) fetch(ctx context.Context, version string) (bundle.Bundle, error) {
	if b, ok := w.cache[version]; ok {
		return b, nil
	}
	w.mu.Lock()
	w.status.PayloadReads++
	w.mu.Unlock()
	b, err := w.m.Read(ctx, w.ref, version)
	if err != nil {
		return bundle.Bundle{}, err
	}
	if err := w.policy.Check(b); err != nil {
		return bundle.Bundle{}, err
	}
	w.cache[version] = b
	// Bound the cache.
	if len(w.cache) > 4 {
		for k := range w.cache {
			if k != version && k != w.st.LastHealthy {
				delete(w.cache, k)
				break
			}
		}
	}
	return b, nil
}

// provision handles an empty runtime directory: first provisioning, or a
// reboot that cleared the memory-backed directory. The app is expected to be
// waiting (fail-closed launcher plus restart policy); restart only if it does
// not become healthy.
func (w *worker) provision(ctx context.Context, version string, content []byte, digest string) error {
	if err := w.dir.write(content); err != nil {
		w.setPhase(PhaseError, err)
		return err
	}
	w.mu.Lock()
	w.st.Written, w.st.WrittenDigest = version, digest
	w.mu.Unlock()
	_ = w.save()
	w.logf("provisioned revision %s into an empty runtime directory", version)
	w.setPhase(PhaseDeploying, nil)
	if err := w.rs.Healthy(ctx); err == nil {
		w.markHealthy(version, digest)
		return nil
	}
	if !w.rs.CanRestart() {
		w.setPhase(PhaseError, errs.New(errs.Unavailable, "the application is not healthy after provisioning"))
		return nil
	}
	w.logf("application not healthy after provisioning; requesting a restart")
	if err := w.rollout(ctx, &Pending{Revision: version, Digest: digest, Phase: "restart", StartedAt: time.Now().UTC()}); err != nil {
		w.mu.Lock()
		w.st.FailedRevision = version
		w.st.Pending = nil
		w.mu.Unlock()
		_ = w.save()
		w.setPhase(PhaseHeld, err)
		return nil
	}
	w.markHealthy(version, digest)
	return nil
}

func (w *worker) markHealthy(version, digest string) {
	w.mu.Lock()
	w.st.LastHealthy, w.st.LastHealthyDigest = version, digest
	w.st.FailedRevision = ""
	w.st.Pending = nil
	w.mu.Unlock()
	_ = w.save()
	w.setPhase(PhaseHealthy, nil)
	w.logf("revision %s is live and healthy", version)
}

// update rolls out changed content to a running application.
func (w *worker) update(ctx context.Context, version string, b bundle.Bundle, content []byte, digest string) error {
	p := &Pending{Revision: version, Digest: digest, Previous: w.st.LastHealthy, PreviousDigest: w.st.LastHealthyDigest, Phase: "write", StartedAt: time.Now().UTC()}
	// Make sure the previous bundle is available for rollback before
	// replacing anything (memory or an immutable provider read).
	if p.Previous != "" {
		if _, err := w.fetch(ctx, p.Previous); err != nil {
			w.logf("previous revision %s unavailable for rollback (%s); continuing", p.Previous, errs.CategoryOf(err))
		}
	}
	w.mu.Lock()
	w.st.Pending = p
	w.mu.Unlock()
	if err := w.save(); err != nil {
		return err
	}
	if err := w.dir.write(content); err != nil {
		w.setPhase(PhaseError, err)
		return err
	}
	w.mu.Lock()
	w.st.Written, w.st.WrittenDigest = version, digest
	w.mu.Unlock()
	_ = w.save()
	w.logf("wrote revision %s", version)
	w.setPhase(PhaseDeploying, nil)
	if err := w.rollout(ctx, p); err != nil {
		w.logf("rollout of revision %s failed (%s); restoring the previous file", version, errs.Sanitize(err).Message)
		w.rollback(ctx, p, err)
		return nil
	}
	w.markHealthy(version, digest)
	return nil
}

// rollout restarts the app (unless file-only), tracks the deployment to
// completion and checks health.
func (w *worker) rollout(ctx context.Context, p *Pending) error {
	start := time.Now()
	defer func() {
		w.mu.Lock()
		w.status.RestartTook = time.Since(start).Round(time.Millisecond).String()
		w.mu.Unlock()
	}()
	if w.rs.CanRestart() {
		if p.DeploymentID == "" {
			p.Phase = "restart"
			p.RequestedAt = time.Now().UTC()
			w.mu.Lock()
			w.st.Pending = p
			w.mu.Unlock()
			_ = w.save()
			id, err := w.rs.Restart(ctx)
			if errs.Is(err, errs.Ambiguous) {
				// Reconcile before retrying: look for the queued deployment.
				time.Sleep(3 * time.Second)
				if found, ok := w.rs.FindSince(ctx, p.RequestedAt); ok {
					id, err = found, nil
				} else {
					id, err = w.rs.Restart(ctx)
				}
			}
			if err != nil {
				return err
			}
			p.DeploymentID = id
			w.mu.Lock()
			w.st.Pending = p
			w.mu.Unlock()
			_ = w.save()
		}
		if err := w.rs.Wait(ctx, p.DeploymentID); err != nil {
			return err
		}
	}
	return w.rs.Healthy(ctx)
}

// rollback restores the previous file, performs one bounded recovery restart
// and flags the failed revision. Cloud state is never rolled back.
func (w *worker) rollback(ctx context.Context, p *Pending, cause error) {
	w.mu.Lock()
	w.st.FailedRevision = p.Revision
	w.mu.Unlock()
	prev, ok := w.cache[p.Previous]
	if p.Previous == "" || !ok {
		w.mu.Lock()
		w.st.Pending = nil
		w.mu.Unlock()
		_ = w.save()
		w.setPhase(PhaseHeld, errs.Newf(errs.Unavailable, "rollout of revision %s failed and no previous revision is available", p.Revision))
		return
	}
	content := prev.Marshal()
	if err := w.dir.write(content); err != nil {
		w.setPhase(PhaseError, err)
		return
	}
	w.mu.Lock()
	w.st.Written, w.st.WrittenDigest = p.Previous, digestOf(content)
	w.st.Pending = &Pending{Revision: p.Previous, Digest: digestOf(content), Phase: "recovery", StartedAt: time.Now().UTC()}
	w.mu.Unlock()
	_ = w.save()
	rec := w.st.Pending
	if err := w.rollout(ctx, rec); err != nil {
		w.logf("recovery restart did not succeed (%s); not retrying automatically", errs.Sanitize(err).Message)
	}
	w.mu.Lock()
	w.st.Pending = nil
	w.mu.Unlock()
	_ = w.save()
	w.setPhase(PhaseHeld, errs.Newf(errs.Unavailable, "revision %s failed to roll out (%s); previous revision %s restored; run leyna retry --binding %s or publish a new revision", p.Revision, errs.Sanitize(cause).Message, p.Previous, w.b.ID))
}

// resume continues a rollout interrupted by a daemon crash.
func (w *worker) resume(ctx context.Context) error {
	p := w.st.Pending
	w.logf("resuming interrupted %s phase for revision %s", p.Phase, p.Revision)
	data, exists, err := w.dir.read()
	if err != nil {
		return err
	}
	onDisk := ""
	if exists {
		onDisk = digestOf(data)
	}
	switch p.Phase {
	case "write":
		if onDisk != p.Digest {
			// The new file was never written: start over.
			w.mu.Lock()
			w.st.Pending = nil
			w.mu.Unlock()
			return w.save()
		}
		fallthrough
	case "restart":
		if p.DeploymentID == "" && !p.RequestedAt.IsZero() {
			if id, ok := w.rs.FindSince(ctx, p.RequestedAt); ok {
				p.DeploymentID = id
			}
		}
		w.setPhase(PhaseDeploying, nil)
		if err := w.rollout(ctx, p); err != nil {
			if p.Previous != "" {
				if _, ferr := w.fetch(ctx, p.Previous); ferr == nil {
					w.rollback(ctx, p, err)
					return nil
				}
			}
			w.mu.Lock()
			w.st.FailedRevision = p.Revision
			w.st.Pending = nil
			w.mu.Unlock()
			_ = w.save()
			w.setPhase(PhaseHeld, err)
			return nil
		}
		w.markHealthy(p.Revision, p.Digest)
	case "recovery":
		_ = w.rollout(ctx, p)
		w.mu.Lock()
		w.st.Pending = nil
		w.mu.Unlock()
		_ = w.save()
	default:
		w.mu.Lock()
		w.st.Pending = nil
		w.mu.Unlock()
		_ = w.save()
	}
	return nil
}
