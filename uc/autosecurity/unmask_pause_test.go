package autosecurity

import "time"

// The tests do not wait between two tries of the unmask.
func init() { unmaskPause = time.Millisecond }
