package api

import (
	"errors"
	"net/http"

	"tim/internal/core"
)

func (s *Server) session(w http.ResponseWriter, r *http.Request) error {
	set, err := s.d.Auth.SetUp(r.Context())
	if err != nil {
		return err
	}
	totp, err := s.d.Auth.TOTPEnabled(r.Context())
	if err != nil {
		return err
	}
	return ok(w, map[string]bool{"set_up": set, "logged_in": s.loggedIn(r), "totp": totp})
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	set, err := s.d.Auth.SetUp(r.Context())
	if err != nil {
		return err
	}
	if set {
		return fail(409, "A password has already been chosen.")
	}
	if err := s.d.Auth.ChoosePassword(r.Context(), in.Password); err != nil {
		return err
	}
	s.event(r.Context(), "", "info", "The password was chosen from "+s.clientIP(r)+".")
	return s.enter(w, r, in.Password, "")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	return s.enter(w, r, in.Password, in.Code)
}

func (s *Server) enter(w http.ResponseWriter, r *http.Request, password, code string) error {
	t, err := s.d.Auth.Login(r.Context(), s.clientIP(r), password, code)
	switch {
	case errors.Is(err, core.ErrNeedCode):
		return &apiError{status: 401, text: "Enter the 6-digit code.", needCode: true}
	case errors.Is(err, core.ErrBadLogin):
		return fail(401, "Wrong password or code.")
	case err != nil:
		return err
	}
	// A login replaces whatever session this browser had.
	if old := token(r); old != "" {
		_ = s.d.Auth.Logout(r.Context(), old)
		s.views.recheck(r.Context(), s.d.Auth, s.d.Now())
	}
	s.setCookie(w, t, cookieAge)
	s.event(r.Context(), "", "info", "Login from "+s.clientIP(r)+".")
	return ok(w, empty{})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	err := s.d.Auth.Logout(r.Context(), token(r))
	s.setCookie(w, "", -1)
	if err != nil {
		return err
	}
	s.views.recheck(r.Context(), s.d.Auth, s.d.Now())
	return ok(w, empty{})
}

func (s *Server) password(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	ctx := s.d.WithSession(r.Context(), token(r))
	if err := s.d.Auth.ChangePassword(ctx, in.Old, in.New); err != nil {
		return err
	}
	s.views.recheck(r.Context(), s.d.Auth, s.d.Now())
	s.event(ctx, "", "info", "The password was changed. Other sessions were ended.")
	return ok(w, empty{})
}

func (s *Server) totpStart(w http.ResponseWriter, r *http.Request) error {
	secret, u, err := s.d.Auth.TOTPStart(r.Context())
	if err != nil {
		return err
	}
	return ok(w, map[string]string{"secret": secret, "url": u})
}

func (s *Server) totpConfirm(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Code string `json:"code"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if err := s.d.Auth.TOTPConfirm(r.Context(), in.Code); err != nil {
		return err
	}
	s.event(r.Context(), "", "info", "Two-step login was turned on.")
	return ok(w, empty{})
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if err := s.d.Auth.TOTPDisable(r.Context(), in.Password, in.Code); err != nil {
		return err
	}
	s.event(r.Context(), "", "warn", "Two-step login was turned off.")
	return ok(w, empty{})
}
