package llm

import (
	"context"
	"encoding/json"
	"io"
	"time"
)

func (stream *codexWebSocketStream) signalReady() { stream.first.Do(func() { close(stream.ready) }) }

func (stream *codexWebSocketStream) next(timeout <-chan time.Time) ([]byte, error) {
	select {
	case <-stream.stop:
		return nil, context.Canceled
	case <-stream.ctx.Done():
		return nil, stream.ctx.Err()
	case <-timeout:
		return nil, ErrStreamIdleTimeout
	case payload := <-stream.inbox.events:
		return stream.inbox.consume(payload), nil
	case <-stream.shared.readerDone:
		select {
		case payload := <-stream.inbox.events:
			return stream.inbox.consume(payload), nil
		default:
		}
		if err := stream.shared.readError(); err != nil {
			return nil, err
		}
		return nil, io.ErrUnexpectedEOF
	}
}

func (stream *codexWebSocketStream) cancel(route codexWebSocketRoute) {
	stream.outcome.Stage = "cancel"
	stream.outcome = *stream.outcome.failure(stream.ctx, "cancelled", context.Canceled)
	stream.outcome.Safety = ReplayCancelled
	route.reportTransport(stream.ctx, "cancelled", HTTPDebugEvent{})
	if stream.prewarm || !stream.reuse || stream.shared.closed() {
		return
	}
	deadline := time.Now().Add(time.Second)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	sent, ack, terminal := false, false, false
	for {
		if !sent && stream.responseID != "" && stream.created && len(stream.inbox.events) == 0 {
			stream.shared.conn.SetWriteDeadline(deadline)
			if stream.shared.conn.WriteJSON(map[string]string{"type": "response.interrupt", "mode": "discard_partial_items", "response_id": stream.responseID}) != nil {
				return
			}
			sent = true
		}
		select {
		case <-timer.C:
			return
		case <-stream.shared.done:
			return
		case payload := <-stream.inbox.events:
			stream.inbox.consume(payload)
			var event struct {
				Type       string `json:"type"`
				ResponseID string `json:"response_id"`
				Response   struct {
					ID string `json:"id"`
				} `json:"response"`
			}
			if json.Unmarshal(payload, &event) != nil || !stream.acceptEvent(payload, event.Type) {
				return
			}
			switch event.Type {
			case "response.interrupt.accepted":
				if !sent || ack || event.ResponseID != stream.responseID {
					return
				}
				ack = true
			case "response.cancelled", "response.canceled", "response.completed":
				if terminal || stream.responseID == "" || event.Response.ID == "" && event.ResponseID == "" {
					return
				}
				terminal = true
				stream.usage = payload
			case "response.interrupt.failed", "response.failed", "response.incomplete", "error":
				stream.usage = payload
				return
			default:
				if terminal {
					return
				}
			}
			if terminal && (!sent || ack) {
				stream.drained = true
				return
			}
		}
	}
}
