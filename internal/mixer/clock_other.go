//go:build !windows

package mixer

import "time"

func enterMixerThread() (leave func(), sleep func(time.Duration)) {
	return func() {}, time.Sleep
}
