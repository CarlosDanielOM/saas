//go:build !linux

package metrics

func processCPUSeconds() float64 {
	return 0
}
