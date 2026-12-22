package wrap

import "os"

// resizeSignals is empty: Windows has no window-size signal.
var resizeSignals []os.Signal
