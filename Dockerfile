# Builder stage
FROM golang:alpine AS builder
RUN apk add --no-cache git
WORKDIR /app
RUN git clone https://github.com/DimmKirr/masterclass-dl.git .
RUN go build -o masterclass-dl .

# Runtime stage
FROM alpine:latest
RUN apk add --no-cache ffmpeg curl tmux python3  # Added python3 here
RUN curl -L https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp -o /usr/local/bin/yt-dlp && chmod +x /usr/local/bin/yt-dlp

COPY --from=builder /app/masterclass-dl /usr/local/bin/masterclass-dl

ENTRYPOINT ["masterclass-dl"]
CMD ["--help"]