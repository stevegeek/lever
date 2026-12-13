package hubapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// DeleteUserSecret removes a user-scope secret of the caller (DELETE
// /api/v1/secrets/{key}). A secret the hub does not hold is already gone,
// so a 404 is success; a request that got no answer is sent again.
func (c *Client) DeleteUserSecret(ctx context.Context, key string) error {
	if key == "" {
		return errors.New("hubapi: deleting a user secret needs a key")
	}
	return retryUnanswered(ctx, func() error {
		err := c.send(ctx, http.MethodDelete, "/api/v1/secrets/"+url.PathEscape(key), nil, nil)
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return nil
		}
		return err
	}, nil)
}
