// Package llmstate coordinates inference across API processes. Quota and
// parameter scopes are deliberately independent of the calling user or role.
package llmstate

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

const queryTimeout = 3 * time.Second

func stateQuery(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(dbaccount.System(ctx, dbaccount.Common), queryTimeout)
}

type Backend struct {
	pool         *pgxpool.Pool
	quota, rules []byte
}

func digest(fields ...string) []byte {
	h := sha256.New()
	for _, s := range fields {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s))))
		h.Write([]byte(s))
	}
	return h.Sum(nil)
}

// New takes the normalized execution endpoint and the actual resolved model.
func New(pool *pgxpool.Pool, backend, base, name, key string, secrets *secretstore.Ring) (*Backend, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid inference endpoint")
	}
	credential := "keyless"
	if key != "" {
		secret, err := secrets.Derive("llm.credential")
		if err != nil {
			return nil, err
		}
		h := hmac.New(sha256.New, secret)
		h.Write([]byte("skadia.llm.credential.v1\x00"))
		h.Write([]byte(key))
		credential = string(h.Sum(nil))
	}
	quota := digest("skadia.llm.quota.v1", u.Scheme, model.CanonicalLLMAPIBaseHost(u), credential)
	path := strings.TrimRight(u.EscapedPath(), "/")
	if path == "" {
		path = "/v1"
	}
	return &Backend{pool: pool, quota: quota, rules: digest("skadia.llm.rules.v1", string(quota), path, backend, name)}, nil
}

func (b *Backend) Policy(effort string) llmwire.Policy {
	p := llmwire.Policy{ReasoningEffort: effort}
	if b != nil {
		p.Load = b.load
		p.Learn = b.learn
		p.Before = b.check
		p.Block = b.block
	}
	return p
}

// Failure to read optional hints or write feedback never replays a request.
var stateFailures atomic.Uint64

func recordFailure(operation string) {
	n := stateFailures.Add(1)
	if n == 1 || n%100 == 0 {
		slog.Warn("LLM state operation failed", "operation", operation, "failures", n)
	}
}

func (b *Backend) load(ctx context.Context, values []string) []llmwire.Rule {
	ctx, cancel := stateQuery(ctx)
	defer cancel()
	rows, err := b.pool.Query(ctx, `SELECT rule,value_key,(extract(epoch FROM expires_at)*1000000)::bigint
 FROM llm_parameter_rules WHERE scope=$1 AND expires_at>statement_timestamp()
 AND (value_key='' OR value_key=ANY($2::text[]))`, b.rules, values)
	if err != nil {
		recordFailure("load")
		return nil
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (llmwire.Rule, error) {
		var rule llmwire.Rule
		err := row.Scan(&rule.Name, &rule.Value, &rule.Version)
		return rule, err
	})
	if err != nil {
		recordFailure("load")
		return nil
	}
	return rules
}

func (b *Backend) learn(ctx context.Context, rules []llmwire.Rule) {
	if len(rules) == 0 || ctx.Err() != nil {
		return
	}
	ctx, cancel := stateQuery(ctx)
	defer cancel()
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		// Serialize only writers for this model, including eviction of value rules.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(b.rules))); err != nil {
			return err
		}
		for _, rule := range rules {
			if rule.Remove {
				_, err := tx.Exec(ctx, `DELETE FROM llm_parameter_rules WHERE scope=$1 AND rule='max_tokens'
      AND (extract(epoch FROM expires_at)*1000000)::bigint=$2`, b.rules, rule.Version)
				if err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO llm_parameter_rules (scope,rule,value_key,expires_at)
     VALUES($1,$2,$3,clock_timestamp()+interval '24 hours')
     ON CONFLICT(scope,rule,value_key) DO UPDATE SET expires_at=EXCLUDED.expires_at`, b.rules, rule.Name, rule.Value); err != nil {
				return err
			}
			if rule.Value != "" {
				if _, err := tx.Exec(ctx, `DELETE FROM llm_parameter_rules WHERE ctid IN
      (SELECT ctid FROM llm_parameter_rules WHERE scope=$1 AND rule=$2 AND value_key<>''
       ORDER BY expires_at DESC,value_key OFFSET 16)`, b.rules, rule.Name); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM llm_parameter_rules WHERE ctid IN
    (SELECT ctid FROM llm_parameter_rules WHERE expires_at<=statement_timestamp()
     ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)`)
		return err
	})
	if err != nil {
		recordFailure("learn")
	}
}

const cleanup = `DELETE FROM llm_backend_state WHERE ctid IN
 (SELECT ctid FROM llm_backend_state WHERE updated_at<statement_timestamp()-interval '24 hours'
  AND (owner IS NULL OR lease_until<=statement_timestamp()) AND blocked_until<=statement_timestamp()
  AND next_eval_at<=statement_timestamp() ORDER BY updated_at LIMIT 64 FOR UPDATE SKIP LOCKED)`

func (b *Backend) block(ctx context.Context, code string, wait time.Duration) {
	ctx, cancel := stateQuery(context.WithoutCancel(ctx))
	defer cancel()
	_, err := b.pool.Exec(ctx, `INSERT INTO llm_backend_state AS s (scope,blocked_until,blocked_code)
  VALUES($1,clock_timestamp()+$2::bigint*interval '1 microsecond',$3)
  ON CONFLICT(scope) DO UPDATE SET blocked_until=GREATEST(s.blocked_until, EXCLUDED.blocked_until),
  blocked_code=CASE WHEN s.blocked_until>clock_timestamp() AND s.blocked_code='quota_exhausted'
                    THEN s.blocked_code ELSE EXCLUDED.blocked_code END,
  updated_at=clock_timestamp()
  WHERE s.blocked_until<EXCLUDED.blocked_until
     OR (EXCLUDED.blocked_code='quota_exhausted' AND s.blocked_code='rate_limited')`, b.quota, min(wait, 24*time.Hour).Microseconds(), code)
	if err != nil {
		recordFailure("block")
		return
	}
	if _, err := b.pool.Exec(ctx, cleanup); err != nil {
		recordFailure("cleanup")
	}
}

func (b *Backend) check(ctx context.Context) error {
	ctx, cancel := stateQuery(ctx)
	defer cancel()
	var code string
	var seconds int64
	err := b.pool.QueryRow(ctx, `SELECT blocked_code,ceil(extract(epoch FROM blocked_until-statement_timestamp()))::bigint
 FROM llm_backend_state WHERE scope=$1 AND blocked_until>statement_timestamp()`, b.quota).Scan(&code, &seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		recordFailure("check")
		return nil
	}
	return &llmwire.LimitError{Code: code, RetryAfter: time.Duration(seconds) * time.Second}
}
