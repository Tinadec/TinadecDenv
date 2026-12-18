//go:build !tsnet

package netbridge

// NewDefaultTSNetRuntime returns the zero-dependency guided runtime adapter when built
// without `-tags tsnet`.
func NewDefaultTSNetRuntime() TSNetRuntime {
	return NewGuidedTSNetRuntime()
}
