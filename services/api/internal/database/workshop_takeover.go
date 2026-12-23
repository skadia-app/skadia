package database

// Automatic takeover: a lease job switches each account to the dated
// workshop history once, without waiting for the user. Review points do
// not hold it back; they stay questions in the workshop afterwards. Only
// legacy data that does not reconcile, a blocking issue or an error keeps
// the account on the legacy data, and the outcome is stored in
// workshop_takeover_checks so it can be shown.
//
// The evaluation reads a repeatable snapshot without the workshop lock. The
// commit then takes the lock without waiting, plans the same request again
// and only writes when the digest is unchanged, so a change in between ends
// the attempt and the next sweep evaluates again. The request ID is fixed
// per account: a repeated commit replays the stored receipt, and the
// journal's unique first sequence admits a single takeover.

// Outcomes stored in workshop_takeover_checks.outcome.
const (
	WorkshopTakeoverActivated  = "activated"
	WorkshopTakeoverUnbalanced = "unbalanced"
	WorkshopTakeoverBlocked    = "blocked"
	WorkshopTakeoverError      = "error"  // a transient failure, retried at next_attempt_at
	WorkshopTakeoverFailed     = "failed" // not retried, see the reasons below
)

// workshopTakeoverItem is stored in workshop_takeover_checks.details:
// the gear or part that holds the takeover back, with the cause.
type workshopTakeoverItem struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Code   string `json:"code"`
	Metric string `json:"metric,omitempty"`
}
