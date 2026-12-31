package mapproxy

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const maxConnsPerServer = 8

// serverPool limits the requests to each server and pauses those that would only
// wait: to a server that cannot be reached, and for a layer whose tiles do not
// arrive. The second says nothing about the server, because the address of one
// layer can be at fault while others load from the same server.
type serverPool struct {
	gate        *gate.Gate[model.TileServer]
	unreachable *pauses[model.TileServer]
	unanswered  *pauses[string]
}

func newServerPool() *serverPool {
	return &serverPool{
		gate:        gate.New[model.TileServer](maxConnsPerServer, gate.Unlimited),
		unreachable: newPauses[model.TileServer](),
		unanswered:  newPauses[string](),
	}
}

// outcome tells what a request says about its server and layer.
type outcome int

const (
	answered outcome = iota
	noConnection
	noAnswer
	// unknown is for a request the client has given up.
	unknown
)

// acquire waits for a free connection to the server. layer is the result of
// tilesOf. The caller must call release once. During a pause it
// returns an *Error at once.
func (p *serverPool) acquire(ctx context.Context, server model.TileServer, layer string) (release func(outcome), err error) {
	if err := p.paused(server, layer); err != nil {
		return nil, err
	}
	leave, err := p.gate.Enter(ctx, server)
	if err != nil {
		return nil, err
	}
	// The pause can have begun while the request waited.
	if err := p.paused(server, layer); err != nil {
		leave()
		return nil, err
	}
	return func(result outcome) {
		switch result {
		case answered:
			p.unreachable.worked(server)
			p.unanswered.worked(layer)
		case noConnection:
			p.unreachable.failed(server)
		case noAnswer:
			p.unanswered.failed(layer)
		case unknown:
		}
		leave()
	}, nil
}

func (p *serverPool) rest(server model.TileServer, layer string) time.Duration {
	return max(p.unreachable.rest(server), p.unanswered.rest(layer))
}

func (p *serverPool) paused(server model.TileServer, layer string) error {
	if rest := p.rest(server, layer); rest > 0 {
		return &Error{Code: CodeTimeout, RetryAfter: rest}
	}
	return nil
}

// retryAfter returns how long a client should wait after a failed request.
func (p *serverPool) retryAfter(server model.TileServer, layer string) time.Duration {
	return max(minRetryAfter, p.rest(server, layer))
}

// minRetryAfter is the wait suggested after a single failure.
const minRetryAfter = 5 * time.Second
