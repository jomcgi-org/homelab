package httpapi

import (
	"net/http"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
)

func (h *Handler) aurora(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	var p connector.AuroraParams
	q, err := query(r, "lat", "lon", "at")
	p.Lat, err = floatParam(q.Get("lat"), "lat", err)
	p.Lon, err = floatParam(q.Get("lon"), "lon", err)
	if q.Has("at") {
		at := q.Get("at")
		p.At = &at
	}
	var env *connector.Envelope
	if err == nil {
		env, err = h.svc.Aurora(p)
	}
	noStore.set(w.Header())
	h.respond(w, r, "aurora", start, env, err)
}
