package linker

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// checkTelemetryCalls reads the description of the host's read service, again
// until it answers or ctx ends, and warns when it has no endpoint Calls, which
// a telemetry service that is older than the Linker lacks.
func (l *Linker) checkTelemetryCalls(ctx context.Context) {
	for pause := l.retryFirst; ; pause = nextPause(pause, l.retryMax) {
		fetchCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		got := l.root.fetchDescription(fetchCtx, host.TelemetryReadName)
		cancel()
		var d describedService
		if got.failure == "" && json.Unmarshal(got.body, &d) == nil {
			if !slices.ContainsFunc(d.Endpoints, func(e describedEndpoint) bool { return e.Name == "Calls" }) {
				l.log.Warn("the telemetry service lacks an endpoint: it is older than the Linker, and a call of the endpoint fails until the telemetry service is of this version",
					slog.String("service", host.TelemetryReadName), slog.String("endpoint", "Calls"))
			}
			return
		}
		if !sleepIn(ctx, pause) {
			return
		}
	}
}
