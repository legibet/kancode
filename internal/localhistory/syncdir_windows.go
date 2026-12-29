package localhistory

// syncDir is a no-op on Windows because FlushFileBuffers fails on
// read-only directory handles.
func syncDir(string) error { return nil }
