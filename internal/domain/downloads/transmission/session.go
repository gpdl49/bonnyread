package transmission

import "context"

type Space struct {
	DefaultSavePath string
	Available       *int64
}

func (c *Client) FreeSpace(ctx context.Context) (Space, error) {
	var session struct {
		SavePath string `json:"download-dir"`
	}
	args := map[string]any{"fields": []string{"download-dir"}}
	if err := c.call(ctx, "session-get", args, &session); err != nil {
		return Space{}, err
	}
	if session.SavePath == "" {
		return Space{}, ErrResponse
	}
	var reply struct {
		Path      string `json:"path"`
		Available *int64 `json:"size-bytes"`
	}
	if err := c.call(ctx, "free-space", map[string]any{"path": session.SavePath}, &reply); err != nil {
		return Space{}, err
	}
	if reply.Path != session.SavePath || reply.Available == nil || *reply.Available < 0 {
		return Space{}, ErrResponse
	}
	return Space{DefaultSavePath: session.SavePath, Available: reply.Available}, nil
}

func (c *Client) AltSpeedActive(ctx context.Context) (bool, error) {
	var session struct {
		Active *bool `json:"alt-speed-enabled"`
	}
	args := map[string]any{"fields": []string{"alt-speed-enabled"}}
	if err := c.call(ctx, "session-get", args, &session); err != nil {
		return false, err
	}
	if session.Active == nil {
		return false, ErrResponse
	}
	return *session.Active, nil
}
