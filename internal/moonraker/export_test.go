package moonraker

import "time"

// SetKeepalive shortens the keepalive for a test; call the returned
// func to restore it.
func SetKeepalive(interval, timeout time.Duration) (restore func()) {
	i, t := keepaliveInterval.Load(), keepaliveTimeout.Load()
	keepaliveInterval.Store(int64(interval))
	keepaliveTimeout.Store(int64(timeout))
	return func() {
		keepaliveInterval.Store(i)
		keepaliveTimeout.Store(t)
	}
}

// LiveReadLoops is how many connection read loops are running.
func LiveReadLoops() int32 { return liveReadLoops.Load() }
