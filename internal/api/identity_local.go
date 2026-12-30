package api

import (
	"net/url"
	"strings"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/lan"
)

func LANAccessToWire(status lan.Status) gen.LanAccess {
	body := gen.LanAccess{Available: status.Available, Enabled: status.Enabled, Port: status.Port,
		Urls: append([]string{}, status.URLs...), Advertising: status.Advertising, FirewallRuleName: lan.FirewallRuleName}
	if status.Fingerprint != "" {
		body.CertFingerprint = &status.Fingerprint
	}
	if status.AdvertiseError != "" {
		body.AdvertiseError = &status.AdvertiseError
	}
	return body
}

func PairingSecretToWire(secret identity.PairingSecret, serverID string, urls []string, fingerprint string) gen.PairingSecret {
	link := url.Values{}
	link.Set("s", serverID)
	link.Set("u", strings.Join(urls, ","))
	if fingerprint != "" {
		link.Set("fp", fingerprint)
	}
	link.Set("c", secret.Secret)
	return gen.PairingSecret{Secret: secret.Secret, Code: secret.Code, ExpiresAt: secret.ExpiresAt,
		Link: "bonnyread://pair?" + link.Encode(), Cap: secret.Cap}
}

func TOTPEnrolmentToWire(value identity.TOTPEnrolment) gen.TotpEnrolment {
	return gen.TotpEnrolment{
		Algorithm: gen.TotpEnrolmentAlgorithm(value.Algorithm), Digits: gen.TotpEnrolmentDigits(value.Digits),
		Period: gen.TotpEnrolmentPeriod(value.Period), OtpauthUri: value.OtpauthUri, Secret: value.Secret,
	}
}

func IdentityMeta(serverID, version, minVersion string, complete bool, providers []identity.OIDCSummary, servers []identity.MediaServerSummary) map[string]any {
	methods := []string{"password"}
	if len(providers) > 0 {
		methods = append(methods, "oidc")
	}
	if len(servers) > 0 {
		methods = append(methods, "media_server")
	}
	oidcProviders := make([]map[string]any, 0, len(providers))
	for _, provider := range providers {
		oidcProviders = append(oidcProviders, map[string]any{"slug": provider.Slug, "displayName": provider.DisplayName})
	}
	mediaServers := make([]map[string]any, 0, len(servers))
	for _, server := range servers {
		mediaServers = append(mediaServers, map[string]any{"id": server.ID, "name": server.Name, "kind": server.Kind})
	}
	return map[string]any{
		"serverId": serverID, "name": "Bonnyread", "version": version,
		"apiVersion": version, "minClientApiVersion": minVersion,
		"signInMethods": methods, "oidcProviders": oidcProviders, "mediaServers": mediaServers, "setupComplete": complete,
	}
}
