# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
FROM golang:1.26-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/chat ./examples/demo/chat && \
    CGO_ENABLED=0 go build -trimpath -o /out/cluster ./examples/cluster

FROM scratch
WORKDIR /app
COPY --from=build /out/ ./
COPY examples/cluster/seed/web/ cluster-web/
COPY examples/demo/chat/web/ web/
USER 65532:65532
