package cross

import (
	"context"

	"tim/internal/api"
)

// API is the service as the web page uses it.
func (s *Service) API() api.Cross { return page{s} }

type page struct{ s *Service }

func (p page) Status(ctx context.Context, slug string) (api.CrossStatus, error) {
	st, err := p.s.Status(ctx)
	if err != nil {
		return api.CrossStatus{}, err
	}
	for _, x := range st.Silos {
		if x.Slug == slug {
			return api.CrossStatus{Running: x.Running || x.Waiting, LastRun: x.LastRun}, nil
		}
	}
	return api.CrossStatus{}, nil
}

func (p page) Results(ctx context.Context) ([]api.CrossResult, error) {
	st, err := p.s.Status(ctx)
	if err != nil {
		return nil, err
	}
	out := []api.CrossResult{}
	for _, r := range st.Results {
		out = append(out, api.CrossResult{At: r.At, Slug: r.Slug, Name: r.Name, Result: r.Result})
	}
	return out, nil
}

func (p page) Run(ctx context.Context, slug string) error { return p.s.Start(ctx, slug) }
