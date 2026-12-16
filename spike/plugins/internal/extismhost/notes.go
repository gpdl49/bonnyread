package extismhost

// GuestToolchainNote records which guest toolchains were used in this spike.
func GuestToolchainNote() string {
	return "Go guest: github.com/extism/go-pdk v1.0.0 (GOOS=wasip1 GOARCH=wasm, -buildmode=c-shared). " +
		"Rust guest: not measured — after one build attempt, Homebrew cargo could not compile wasm32-unknown-unknown guests (E0463: can't find crate for `core`); Rust sources under guest/bonny/rust and guest/extism/rust are reference-only."
}