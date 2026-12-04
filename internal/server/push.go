package server

import (
	"net/http"

	"anypanel2/internal/panel"
)

// Notifications on the administrators' phones (Web Push). Managing devices needs a login session, like the Telegram bot.

func (s *Server) pushInfo(w http.ResponseWriter, r *http.Request) {
	v, err := s.svc.PushInfo(r.Context())
	s.respond(w, v, err)
}

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[panel.PushSubscribeInput](w, r)
	if !ok {
		return
	}
	v, err := s.svc.PushSubscribe(r.Context(), in)
	s.respond(w, v, err)
}

func (s *Server) pushSetEvents(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[struct {
		Events []string `json:"events"`
	}](w, r)
	if !ok {
		return
	}
	v, err := s.svc.PushSetEvents(r.Context(), r.PathValue("id"), in.Events)
	s.respond(w, v, err)
}

func (s *Server) pushTest(w http.ResponseWriter, r *http.Request) {
	s.respond(w, map[string]string{"status": "sent"}, s.svc.PushTest(r.Context(), r.PathValue("id")))
}

func (s *Server) pushDelete(w http.ResponseWriter, r *http.Request) {
	s.respond(w, map[string]string{"status": "ok"}, s.svc.PushUnsubscribe(r.Context(), r.PathValue("id")))
}
