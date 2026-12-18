package main

// refusal is what build-link says on standard error, with exit 2, on a host
// it does not run on; make build-link says the same there without building
// it.
const refusal = "build-link runs on macOS and Linux hosts (qemu builds); make test " +
	"and make lint run on any host"
