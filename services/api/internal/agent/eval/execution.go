package eval

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmstate"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	CaseTimeout    = 150 * time.Second
	RoleTimeout    = 35 * time.Minute
	maxResultBytes = 256 << 10
)

type Progress struct {
	Type     string `json:"type"`
	Role     string `json:"role"`
	CaseID   string `json:"case_id"`
	Finished int    `json:"finished"`
	Total    int    `json:"total"`
	Attempts int    `json:"attempts"`
	Phase    string `json:"phase"`
}

type Result struct {
	Type   string `json:"type"`
	Report Report `json:"report"`
}

func CaseCount(cfg model.LLMSystemConfig) int {
	r := Runner{cases: DefaultCases()}
	return len(r.applicableCases(Candidate{Role: cfg.Role, Capabilities: cfg.CapabilityFlags}))
}

func (r *Runner) execute(ctx context.Context, candidate Candidate, cases []Case, alternate bool) (Report, error) {
	var guard func(context.Context, pgx.Tx) error
	var lease *llmstate.Lease
	if r.pool != nil {
		backend, err := llmstate.New(r.pool, candidate.BackendType, candidate.APIBase, candidate.ModelName, candidate.APIKey, r.secrets)
		if err != nil {
			return Report{}, llmstate.ErrUnavailable
		}
		rpm := 0
		if candidate.BackendType == model.LLMBackendOpenAI || candidate.BackendType == model.LLMBackendAnthropic {
			rpm = 5
		}
		if r.rpm != nil {
			rpm = *r.rpm
		}
		ctx, lease, err = backend.Acquire(ctx, candidate.Role, candidate.Revision, rpm)
		if err != nil {
			return Report{}, err
		}
		defer lease.Release()
		guard = lease.Guard
		candidate.policy = backend.Policy(candidate.ReasoningEffort)
	}
	report := Report{
		Status:   model.LLMEvalStatusFailed,
		Identity: candidate.Identity,
		SuiteID:  r.suiteID, SuiteHash: r.suiteHash, SuiteCaseCount: len(cases),
		StartedAt: r.now().UTC(), Cases: make([]CaseResult, 0, len(cases)),
	}
	progress := Progress{Type: "progress", Role: candidate.Role, Total: len(cases)}
	send := func(phase string) error {
		progress.Phase = phase
		if r.progress != nil && r.progress(progress) != nil {
			return context.Canceled
		}
		return nil
	}
	// Only the reservation notification overlaps inference. Join its writer
	// before the next reservation, case result or report commit. A slow
	// browser must not consume the spacing interval before the POST starts.
	ctx, abort := context.WithCancel(ctx)
	defer abort()
	var output sync.WaitGroup
	candidate.policy.OnFallback = func() { report.ReasoningEffortOmitted = true }
	candidate.policy.Before = func(attempt context.Context) error {
		output.Wait()
		if err := attempt.Err(); err != nil {
			return err
		}
		if lease != nil {
			waitCtx, cancel := context.WithCancel(attempt)
			defer cancel()
			err := lease.Reserve(waitCtx, func() {
				if send("waiting") != nil {
					cancel()
				}
			})
			if err != nil {
				return err
			}
		}
		progress.Attempts++
		if r.progress != nil {
			p := progress
			p.Phase = "running"
			output.Go(func() {
				if r.progress(p) != nil {
					abort()
				}
			})
		}
		return nil
	}
	for _, tc := range cases {
		if ctx.Err() != nil {
			return report.interrupt(context.Cause(ctx)), nil
		}
		progress.CaseID = tc.ID
		if err := send("running"); err != nil {
			return report.interrupt(context.Canceled), nil
		}
		probe, cancel := context.WithTimeout(ctx, CaseTimeout)
		transcript, err := r.client.RunCase(probe, candidate, tc)
		output.Wait()
		if probe.Err() != nil {
			err = context.Cause(probe)
		}
		cancel()
		if err != nil {
			return report.interrupt(err), nil
		}
		result := validateCase(tc, transcript)
		if !result.Passed {
			report.FailedCases = append(report.FailedCases, tc.ID)
		}
		report.Cases = append(report.Cases, result)
		progress.Finished++
		if err := send("checked"); err != nil {
			return report.interrupt(context.Canceled), nil
		}
	}
	if ctx.Err() != nil {
		return report.interrupt(context.Cause(ctx)), nil
	}
	report.Completed = true
	report.CompletedAt = r.now().UTC()
	if len(report.FailedCases) == 0 {
		report.Status = model.LLMEvalStatusPassed
	}
	raw, err := json.Marshal(Result{Type: "result", Report: report})
	if err != nil || len(raw)+1 > maxResultBytes {
		return Report{Cases: []CaseResult{}, SuiteCaseCount: len(cases)}.interrupt(&llmwire.InterruptedError{Code: "response_too_large"}), nil
	}
	save, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := r.store.SaveLLMEvaluation(save, candidate.Role, report.Status, report, alternate, candidate.Revision, guard); err != nil {
		switch {
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case errors.Is(err, pgx.ErrNoRows):
			err = llmstate.ErrChanged
		case !errors.Is(err, llmstate.ErrUnavailable):
			err = &llmwire.InterruptedError{Code: "storage_error"}
		}
		return report.interrupt(err), nil
	}
	return report, nil
}

func (report Report) interrupt(err error) Report {
	report.Status = "interrupted"
	report.Completed = false
	report.CompletedAt = time.Time{}
	code, wait := llmwire.Limit(err)
	switch {
	case code != "":
		report.Code = code
		report.RetryAfter = int(math.Ceil(wait.Seconds()))
	case errors.Is(err, llmstate.ErrChanged):
		report.Code = "config_changed"
	case errors.Is(err, llmstate.ErrUnavailable):
		report.Code = "coordination_unavailable"
	case errors.Is(err, context.Canceled):
		report.Code = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		report.Code = "timeout"
	default:
		report.Code = "provider_error"
		if n, ok := errors.AsType[net.Error](err); ok && n.Timeout() {
			report.Code = "timeout"
		}
		if e, ok := errors.AsType[*llmwire.InterruptedError](err); ok {
			switch e.Code {
			case "response_too_large", "invalid_response", "reasoning_no_output", "reasoning_limit", "filtered", "token_limit", "context_budget", "storage_error":
				report.Code = e.Code
			}
		}
	}
	return report
}
