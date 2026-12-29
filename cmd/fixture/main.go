// Command fixture runs the synthetic providers for a dedicated NZBFast instance.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/fixture"
)

func main() {
	httpAddress := flag.String("http", "127.0.0.1:8081", "fixture HTTP listen address")
	nntpAddress := flag.String("nntp", "127.0.0.1:8119", "fixture NNTP listen address")
	publicURL := flag.String("origin", "http://127.0.0.1:8081", "fixture HTTP origin visible to Bonnyread")
	announce := flag.Bool("announce-listeners", false, "write bound listener addresses as JSON to stdout and default the origin to the bound HTTP listener")
	flag.Parse()

	explicitOrigin := false
	flag.Visit(func(option *flag.Flag) {
		if option.Name == "origin" {
			explicitOrigin = true
		}
	})
	origin, err := url.Parse(*publicURL)
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		log.Fatal("invalid fixture origin")
	}
	key := requiredEnv("BONNYREAD_FIXTURE_INDEXER_KEY")
	username := requiredEnv("BONNYREAD_FIXTURE_NNTP_USER")
	password := requiredEnv("BONNYREAD_FIXTURE_NNTP_PASSWORD")

	nntpListener, err := net.Listen("tcp", *nntpAddress)
	if err != nil {
		log.Fatalf("bind fixture NNTP listener: %v", err)
	}
	httpListener, err := net.Listen("tcp", *httpAddress)
	if err != nil {
		log.Fatalf("bind fixture HTTP listener: %v", err)
	}

	if *announce {
		httpAddr := httpListener.Addr().String()
		if !explicitOrigin {
			origin = &url.URL{Scheme: "http", Host: httpAddr}
		}
		listeners := struct {
			HTTP string `json:"http"`
			NNTP string `json:"nntp"`
		}{HTTP: httpAddr, NNTP: nntpListener.Addr().String()}
		if err := json.NewEncoder(os.Stdout).Encode(listeners); err != nil {
			log.Fatal("announce fixture listeners failed")
		}
	}

	go func() { log.Fatal(fixture.ServeNNTP(nntpListener, username, password)) }()
	server := http.Server{
		Handler:           fixture.HTTP(origin, key),
		ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 30 * time.Second,
	}
	log.Fatal(server.Serve(httpListener))
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		log.Fatalf("%s is required", name)
	}
	return value
}
