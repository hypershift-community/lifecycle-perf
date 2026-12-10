FROM registry.ci.openshift.org/openshift/release:rhel-9-release-golang-1.25-openshift-5.0@sha256:e5f7b6b4a4acca98b5213f3e3b9248cafb73b8823bd98c424c5de6df78660588 AS builder
ENV GOFLAGS=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/hcp-perf ./cmd/hcp-perf

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest@sha256:969c614c9128a36df6652a1b2a4e8cd20f3bb8ee0e95b4a2942389d374e82d74
COPY --from=builder /out/hcp-perf /usr/local/bin/hcp-perf
USER 1001
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/hcp-perf"]
CMD ["serve"]
