package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

const emailRunningJobTimeout = 15 * time.Minute

// emailStoreTimeout bounds a write to the outbox that a stop does not interrupt.
//
// The process waits 20 s for its workers. A stop during the sign-in takes up to
// two phases of the mail server (smtpTimeout) and the release of the jobs, a stop
// during a mail one phase, its result and the release: 15 s each.
const emailStoreTimeout = 5 * time.Second

type EmailWorker struct {
	id        string // stored with the jobs it claims; no other worker has it
	mailer    *Mailer
	batchSize int
}

// NewEmailWorker returns a worker. Processes that share a database need
// different ids: the id tells which of them holds a claimed job.
func NewEmailWorker(id string, mailer *Mailer, batchSize int) *EmailWorker {
	if batchSize <= 0 {
		batchSize = 10
	}
	return &EmailWorker{id: id, mailer: mailer, batchSize: batchSize}
}

func (w *EmailWorker) ProcessOnce(ctx context.Context) error {
	if w == nil || w.mailer == nil || w.mailer.outbox == nil {
		return fmt.Errorf("email worker is not fully configured")
	}
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	now := time.Now()
	if err := w.mailer.outbox.ExpirePending(ctx, now); err != nil {
		return err
	}
	if err := w.mailer.outbox.RequeueStaleRunning(ctx, now.Add(-emailRunningJobTimeout), now); err != nil {
		return err
	}
	// An interrupted claim could take jobs without saying which.
	if ctx.Err() != nil {
		return nil
	}
	var jobs []EmailJob
	if err := emailStoreWrite(ctx, func(ctx context.Context) (err error) {
		jobs, err = w.mailer.outbox.Claim(ctx, w.id, w.batchSize, now)
		return err
	}); err != nil {
		return err
	}
	for i, job := range jobs {
		if ctx.Err() != nil {
			return w.release(ctx, jobs[i:])
		}
		// Another server may have the key of an unreadable job, so its wait
		// does not grow.
		sendErr, attempts := job.Unreadable, 2
		if sendErr == nil {
			sendErr, attempts = w.mailer.sendTemplate(ctx, job.Recipient, job.TemplateKey, job.Locale, job.Payload), job.Attempts
		}
		if sendErr != nil && ctx.Err() != nil {
			// The stop interrupted this mail. The next process tries it at once.
			return w.release(ctx, jobs[i:])
		}
		if sendErr != nil {
			slog.Warn("email worker: mail not sent", "job_id", job.ID, "template", job.TemplateKey, "error", sendErr)
		}
		err := emailStoreWrite(ctx, func(ctx context.Context) error {
			if sendErr == nil {
				return w.mailer.outbox.MarkSent(ctx, job.ID, w.id)
			}
			return w.mailer.outbox.MarkFailed(ctx, job.ID, w.id, sendErr, time.Now().Add(emailRetryBackoff(attempts)))
		})
		if errors.Is(err, errEmailJobNotClaimed) {
			// The other jobs were claimed at the same time, so another process
			// may have them too.
			slog.Warn("email worker: result not stored, leaving the rest", "job_id", job.ID, "template", job.TemplateKey, "error", err)
			return w.release(ctx, jobs[i+1:])
		}
		if err != nil {
			return errors.Join(err, w.release(ctx, jobs[i+1:]))
		}
	}
	return nil
}

// release gives back jobs that were not sent, so that any process can take them
// at once.
func (w *EmailWorker) release(ctx context.Context, jobs []EmailJob) error {
	return emailStoreWrite(ctx, func(ctx context.Context) error { return w.mailer.outbox.Release(ctx, w.id, jobs) })
}

// emailStoreWrite runs a write to the outbox to its end when ctx is cancelled:
// what happened to a claimed job has to be stored also while the process stops.
func emailStoreWrite(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), emailStoreTimeout)
	defer cancel()
	return write(ctx)
}

func (w *EmailWorker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if err := w.ProcessOnce(ctx); err != nil {
			slog.Warn("email worker: process batch failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func emailRetryBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return time.Minute
	}
	if attempt == 2 {
		return 5 * time.Minute
	}
	return 30 * time.Minute
}
