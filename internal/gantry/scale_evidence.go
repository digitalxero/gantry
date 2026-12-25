package gantry

// Attach the allocation observed at the readiness barrier to each metric
// round. This is historical evidence, not another desired replica count.
type scaleReading struct {
	Generation int64 `json:"generation"`
	Demand     int64 `json:"demand"`
	Stable     int64 `json:"stable"`
	Candidate  int64 `json:"candidate"`
}

func (s *scaleReading) acceptable(p *rolloutProgress, phase string) bool {
	if p.Autoscaling == nil {
		return s == nil
	}
	if s == nil || s.Generation < 1 || s.Demand < 1 || s.Demand > p.Autoscaling.MaxReplicas ||
		s.Stable < 0 || s.Stable > p.Autoscaling.MaxReplicas || (p.Stable == nil) != (s.Stable == 0) {
		return false
	}
	if phase == "preview" || phase == "routing_live" {
		pct := p.Autoscaling.PreviewPercent
		if p.Stable == nil || pct < 1 || s.Stable < fraction(s.Demand, 100-pct) {
			return false
		}
		// A fresh cohort check may take place with a fully warmed
		// candidate. Cutover itself always requires full capacity.
		if phase == "preview" && s.Candidate == fraction(s.Demand, pct) {
			return true
		}
	}
	return s.Candidate == s.Demand
}

// A change that arrived after the last round needs a new sample before
// authority to cut over or retire. Keep the original analysis budget and
// the valid streak. Normal autoscaling is not a failed health check.
func (w *analysisWindow) resized(next *scaleReading) bool {
	return next != nil && (w.Scale == nil || next.Generation != w.Scale.Generation || next.Demand != w.Scale.Demand)
}
