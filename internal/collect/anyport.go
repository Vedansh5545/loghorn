//go:build anyport

package collect

// The root package's tests build loghorn with this tag: they run the real
// program, which must not take a real serve's ports.
func init() { httpPort, grpcPort = 0, 0 }
