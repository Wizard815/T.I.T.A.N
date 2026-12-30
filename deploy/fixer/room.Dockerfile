FROM golang:1.24.9
COPY go.mod go.sum /tmp/m/
RUN cd /tmp/m && go mod download && rm -rf /tmp/m
