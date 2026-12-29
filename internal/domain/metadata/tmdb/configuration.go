package tmdb

import (
	"context"
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

type ImageConfiguration struct {
	BaseURL       string   `json:"base_url"`
	SecureBaseURL string   `json:"secure_base_url"`
	BackdropSizes []string `json:"backdrop_sizes"`
	LogoSizes     []string `json:"logo_sizes"`
	PosterSizes   []string `json:"poster_sizes"`
	ProfileSizes  []string `json:"profile_sizes"`
	StillSizes    []string `json:"still_sizes"`
}

// Configuration fetches the image configuration and caches it for the configured
// TTL. Concurrent misses share one successful refresh.
func (c *Client) Configuration(ctx context.Context) (ImageConfiguration, error) {
	select {
	case c.configGate <- struct{}{}:
		defer func() { <-c.configGate }()
	case <-ctx.Done():
		return ImageConfiguration{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return ImageConfiguration{}, err
	}

	if !c.now().Before(c.expiresAt) {
		var response struct {
			Images ImageConfiguration `json:"images"`
		}
		if _, err := c.get(ctx, "/configuration", nil, metadata.Validators{}, &response); err != nil {
			return ImageConfiguration{}, err
		}
		if response.Images.SecureBaseURL == "" {
			return ImageConfiguration{}, errors.New("TMDb configuration is missing the secure image base URL")
		}
		c.config, c.expiresAt = response.Images, c.now().Add(c.configTTL)
	}

	config := c.config
	config.BackdropSizes = slices.Clone(config.BackdropSizes)
	config.LogoSizes = slices.Clone(config.LogoSizes)
	config.PosterSizes = slices.Clone(config.PosterSizes)
	config.ProfileSizes = slices.Clone(config.ProfileSizes)
	config.StillSizes = slices.Clone(config.StillSizes)
	return config, nil
}
