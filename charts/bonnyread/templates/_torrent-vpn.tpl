{{/* Both CIDR families share one policy. Netfilter state outlives the sidecar. */}}
{{- define "bonnyread.torrentFirewall" -}}
{{- $cluster := .cluster }}
{{- $denied := concat .nonPublic $cluster | uniq }}
add table inet bonnyread_vpn
delete table inet bonnyread_vpn
table inet bonnyread_vpn {
    chain input {
        type filter hook input priority filter; policy drop;
        ct state invalid drop
        # IPv6 router and neighbor discovery is needed on the pod interface.
        iifname "eth0" ip6 hoplimit 255 icmpv6 type { nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept
        iifname "tailscale0" tcp dport 8080 drop
        ct state established,related accept
        iifname "tailscale0" accept
        {{- range $cluster }}
        iifname "eth0" {{ if contains ":" . }}ip6{{ else }}ip{{ end }} saddr {{ . }} tcp dport 8080 ct state new accept
        {{- end }}
    }

    chain output {
        type filter hook output priority filter; policy drop;
        ct state invalid drop
        # Only tailscaled and its own control-plane sockets run as UID 0.
        meta skuid 0 accept
        oifname "eth0" ip6 hoplimit 255 icmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert } accept
        {{- range $cluster }}
        oifname "eth0" {{ if contains ":" . }}ip6{{ else }}ip{{ end }} daddr {{ . }} tcp sport 8080 ct direction reply ct state established accept
        {{- end }}
        {{- range $denied }}
        oifname "tailscale0" {{ if contains ":" . }}ip6{{ else }}ip{{ end }} daddr {{ . }} drop
        {{- end }}
        oifname "tailscale0" accept
    }

    chain forward {
        type filter hook forward priority filter; policy drop;
    }
}
{{- end }}

{{- define "bonnyread.torrentFirewallSetup" -}}
nft -f /etc/bonnyread-vpn/firewall.nft
# These rules precede Tailscale's policy routing. nftables limits their use
# to tracked Web API replies for non-root sockets.
{{- range . }}
ip {{ if contains ":" . }}-6{{ else }}-4{{ end }} rule del pref 100 to {{ . }} lookup main 2>/dev/null || true
ip {{ if contains ":" . }}-6{{ else }}-4{{ end }} rule add pref 100 to {{ . }} lookup main
{{- end }}
{{- end }}
