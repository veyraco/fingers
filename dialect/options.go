package dialect

// CheckOptions refuses options that the request would not carry out (FG19, GR76). It does not do it yet.
func CheckOptions(_ Family, _ CallOptions) error { return nil }
