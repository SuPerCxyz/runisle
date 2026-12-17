package runtime

import (
	"context"

	"runisle/internal/guestarchive"
	"runisle/internal/nativeguest"
)

func (n *Native) GuestDirectory(ctx context.Context, ref Ref, q guestarchive.DirectoryRequest) (guestarchive.DirectoryResult, error) {
	if !q.Valid() {
		return guestarchive.DirectoryResult{}, invalidTransfer()
	}
	response, err := n.guest(ctx, ref, nativeguest.Request{Action: "directory", Incarnation: ref.ID, Directory: &q})
	return checkedDirectory(q, response.Directory, err)
}

func (c *NativeClient) GuestDirectory(ctx context.Context, ref Ref, q guestarchive.DirectoryRequest) (guestarchive.DirectoryResult, error) {
	if !q.Valid() {
		return guestarchive.DirectoryResult{}, invalidTransfer()
	}
	response, err := c.call(ctx, nativeRequest{Action: "directory", Ref: ref, Directory: &q})
	return checkedDirectory(q, response.Directory, err)
}

func checkedDirectory(q guestarchive.DirectoryRequest, result *guestarchive.DirectoryResult, err error) (guestarchive.DirectoryResult, error) {
	if err != nil {
		return guestarchive.DirectoryResult{}, err
	}
	if result == nil {
		return guestarchive.DirectoryResult{}, nativeUnknown()
	}
	if err := verifyDirectory(q, *result); err != nil {
		return guestarchive.DirectoryResult{}, err
	}
	return *result, nil
}
