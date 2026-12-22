package soma

import "context"

// LimitWindow is a provider's observation of one subscription usage window.
// Name is a stable window identifier, never an account or user identifier.
// Account is the configured label of an additional account, "" for the default.
type LimitWindow struct {
	Account       string  `json:"account,omitempty"`
	Name          string  `json:"name"`
	UsedPercent   float64 `json:"usedPercent"`
	WindowMinutes int     `json:"windowMinutes"`
	ResetsAt      int64   `json:"resetsAt"` // Unix seconds
}

type limitReporterKey struct{}

// WithLimitReporter returns a context that delivers provider observations to fn.
func WithLimitReporter(ctx context.Context, fn func(...LimitWindow)) context.Context {
	return context.WithValue(ctx, limitReporterKey{}, fn)
}

// ReportLimits reports observed windows synchronously if a reporter is installed.
func ReportLimits(ctx context.Context, windows ...LimitWindow) {
	if fn, _ := ctx.Value(limitReporterKey{}).(func(...LimitWindow)); fn != nil {
		fn(windows...)
	}
}
