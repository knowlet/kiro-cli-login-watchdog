package kiro

// Hooks let tests observe kill and release ordering. They are nil in production.
var (
	probeReleaseHook func()
	// probeCancelHook runs on the cancellation goroutine before it kills.
	probeCancelHook func()
	// probeStoppedHook waits for the cancellation goroutine when a test sets it.
	// Production waits on the channel directly.
	probeStoppedHook func(stopped <-chan struct{})
)

func runProbeReleaseHook() {
	if probeReleaseHook != nil {
		probeReleaseHook()
	}
}

func runProbeCancelHook() {
	if probeCancelHook != nil {
		probeCancelHook()
	}
}

func waitForProbeStop(stopped <-chan struct{}) {
	if probeStoppedHook != nil {
		probeStoppedHook(stopped)
		return
	}
	<-stopped
}
