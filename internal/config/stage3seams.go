package config

// Stage 3 seams. scion.telemetry is removed and fails the load (stage 3,
// package 5). Package 4 rewrites internal/cli/host's apply and doctor, which
// still read the posture (ensureScionTelemetry, checkScionTelemetry), so the
// build holds with the posture fixed at off until they drop it. The packages
// ship in one release: this file goes with package 4's merge.

// ScionTelemetryMode is the agents' sciontool telemetry posture: always off.
type ScionTelemetryMode string

const (
	ScionTelemetryOff          ScionTelemetryMode = "off"
	ScionTelemetryScionDefault ScionTelemetryMode = "scion-default"
)

// EffectiveScionTelemetry is always ScionTelemetryOff.
func (a *App) EffectiveScionTelemetry() ScionTelemetryMode { return ScionTelemetryOff }
