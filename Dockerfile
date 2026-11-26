FROM golang:1.27.1 AS go-build
WORKDIR /src
COPY go/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tidelock ./cmd/tidelock

FROM gcr.io/distroless/static-debian12:nonroot AS go
COPY --from=go-build /out/tidelock /tidelock
ENTRYPOINT ["/tidelock"]

FROM mcr.microsoft.com/dotnet/sdk:10.0 AS dotnet-build
WORKDIR /src
COPY NuGet.Config ./
COPY csharp/ ./csharp/
RUN dotnet publish csharp/src/Tidelock.Cli/Tidelock.Cli.csproj --configuration Release --output /out

FROM mcr.microsoft.com/dotnet/runtime:10.0 AS dotnet
WORKDIR /app
COPY --from=dotnet-build /out/ ./
ENTRYPOINT ["dotnet", "/app/Tidelock.Cli.dll"]
