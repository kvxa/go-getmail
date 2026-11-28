FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-$(go env GOOS)} GOARCH=${TARGETARCH:-$(go env GOARCH)} \
    go build -trimpath -ldflags="-s -w" -o /out/go-getmail ./cmd/go-getmail

FROM alpine:3.21
RUN apk --no-cache --update upgrade && apk --no-cache add ca-certificates tzdata

COPY --from=build /out/go-getmail /usr/local/bin/go-getmail

RUN addgroup -g 993 -S serve && \
    adduser -u 993 -h /data -S -D -G serve serve

WORKDIR /data
USER serve

CMD [ "/usr/local/bin/go-getmail" ]
