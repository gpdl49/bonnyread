// Command fixture runs the synthetic providers for a dedicated NZBFast instance.
package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gpdl49/bonnyread/internal/fixture"
)

func main() {
	httpAddress := flag.String("http", "127.0.0.1:8081", "fixture HTTP listen address")
	nntpAddress := flag.String("nntp", "127.0.0.1:8119", "fixture NNTP listen address")
	publicURL := flag.String("origin", "http://127.0.0.1:8081", "fixture HTTP origin visible to Bonnyread")
	flag.Parse()

	origin, err := url.Parse(*publicURL)
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		log.Fatal("invalid fixture origin")
	}
	key := requiredEnv("BONNYREAD_FIXTURE_INDEXER_KEY")
	username := requiredEnv("BONNYREAD_FIXTURE_NNTP_USER")
	password := requiredEnv("BONNYREAD_FIXTURE_NNTP_PASSWORD")

	listener, err := net.Listen("tcp", *nntpAddress)
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(fixture.ServeNNTP(listener, username, password)) }()
	server := http.Server{
		Addr: *httpAddress, Handler: fixture.HTTP(origin, key),
		ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: 30 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		log.Fatalf("%s is required", name)
	}
	return value
}
