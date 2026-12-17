package nativeguest

// Old hosts can still send these requests. Do not dial or bind a socket,
// start a background service or upgrade a Guest control stream.
func retiredTestPort() Response { return Response{Error: "UNSUPPORTED_CAPABILITY"} }
