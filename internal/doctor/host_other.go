//go:build !linux

package doctor

func hostChecks() []result {
	return nil
}
