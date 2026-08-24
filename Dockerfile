# ---- Frontend ----
FROM node:22-alpine AS webbuild
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ .
RUN npm run build

# ---- Backend ----
FROM golang:1.25 AS gobuild
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=webbuild /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /snapfix ./cmd/snapfix

# ---- Runtime ----
# Debian over Alpine: complete ffmpeg codec set (libx264/x265, NVENC/QSV/
# VAAPI support compiled in) plus exiftool from apt.
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
        ffmpeg \
        libimage-exiftool-perl \
        intel-media-va-driver \
        mesa-va-drivers \
        ca-certificates \
        tzdata \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -u 1000 -m snapfix \
    && mkdir -p /input /output /data \
    && chown snapfix:snapfix /input /output /data

COPY --from=gobuild /snapfix /usr/local/bin/snapfix

USER snapfix
ENV SNAPFIX_BIND=:8080
VOLUME ["/input", "/output", "/data"]
EXPOSE 8080
ENTRYPOINT ["snapfix"]
CMD ["serve", "--no-browser"]
