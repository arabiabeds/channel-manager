package events

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/arabiabeds/channel-manager/internal/store"
)

const maxBody = 6 << 20

// ReceiveStore stores received events.
type ReceiveStore interface {
	SaveEvent(ctx context.Context, ev store.InboundEvent) error
}

// Handler receives Push Hub deliveries. It stores events and never applies them.
func Handler(st ReceiveStore, sources map[string]Source, token string, log *slog.Logger) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		src, ok := sources[r.Header.Get("X-Hub-Source")]
		if !ok {
			http.Error(w, "unknown source", http.StatusBadRequest)
			return
		}
		source := r.Header.Get("X-Hub-Source")
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "cannot read body", http.StatusBadRequest)
			return
		}
		env, err := src.Envelope(body)
		if err != nil || env.EventID == "" {
			log.Warn("unreadable event", "source", source)
			http.Error(w, "unreadable event", http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256(body)
		ev := store.InboundEvent{
			Source: source, SourceEventID: env.EventID, BodySHA256: sum[:],
			HubEventID: r.Header.Get("X-Hub-Event-Id"), SourceHotelRef: env.HotelRef,
			DataType: env.DataType, EventTime: env.EventTime, Body: body,
		}
		if err := st.SaveEvent(r.Context(), ev); err != nil {
			log.Error("save event", "source", source, "event_id", env.EventID, "err", err)
			http.Error(w, "store failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
