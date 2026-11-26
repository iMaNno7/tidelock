using System.Collections.Concurrent;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json;
using Tidelock.Core;
using Xunit;

namespace Tidelock.Tests;

public sealed class HttpAppTests
{
    [Fact]
    public async Task ApiValidatesBodiesAndReplaysDurableCommands()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        var config = ConfigLine(100);
        var app = HttpApp.Open(path, config);
        await using var server = await TestServer.Start(app);
        using var client = new HttpClient();
        try
        {
            Assert.Equal(HttpStatusCode.OK, (await client.GetAsync(server.Url + "healthz")).StatusCode);
            var command = "{\"type\":\"pay\",\"id\":\"p1\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":20,\"priority\":\"normal\"}";
            var post = await client.PostAsync(server.Url + "v1/commands", new StringContent(command + "\n", Encoding.UTF8, "application/json"));
            Assert.Equal(HttpStatusCode.OK, post.StatusCode);
            using (var result = JsonDocument.Parse(await post.Content.ReadAsByteArrayAsync()))
            {
                Assert.Equal(2, result.RootElement.GetProperty("line").GetInt64());
                var item = Assert.Single(result.RootElement.GetProperty("events").EnumerateArray());
                Assert.Equal("EUR", item.GetProperty("stream").GetString());
                Assert.Equal("settle,p1,gross", item.GetProperty("event").GetString());
            }
            var payment = await client.GetAsync(server.Url + "v1/payments/p1");
            using (var result = JsonDocument.Parse(await payment.Content.ReadAsByteArrayAsync()))
            {
                Assert.Equal("settled", result.RootElement.GetProperty("status").GetString());
                Assert.Equal("", result.RootElement.GetProperty("reason").GetString());
            }
            var account = await client.GetAsync(server.Url + "v1/accounts/EUR/A");
            using (var result = JsonDocument.Parse(await account.Content.ReadAsByteArrayAsync()))
                Assert.Equal(80, result.RootElement.GetProperty("balance").GetInt64());

            foreach (var (body, expected) in new (byte[]? Body, HttpStatusCode Status)[]
            {
                (null, HttpStatusCode.BadRequest),
                (Encoding.UTF8.GetBytes("{}\n{}"), HttpStatusCode.BadRequest),
                (Encoding.UTF8.GetBytes("{}\n\n"), HttpStatusCode.BadRequest),
                (new byte[65_537], HttpStatusCode.RequestEntityTooLarge)
            })
            {
                using var content = body is null ? null : new ByteArrayContent(body);
                var response = await client.PostAsync(server.Url + "v1/commands", content);
                Assert.Equal(expected, response.StatusCode);
            }
            Assert.Equal(HttpStatusCode.NotFound, (await client.GetAsync(server.Url + "v1/payments/missing")).StatusCode);
            var digestResponse = await client.GetAsync(server.Url + "v1/digest");
            using var digestJson = JsonDocument.Parse(await digestResponse.Content.ReadAsByteArrayAsync());
            var digest = digestJson.RootElement.GetProperty("digest").GetString();
            Assert.Equal(1UL, digestJson.RootElement.GetProperty("lines").GetUInt64());
            await server.Stop();
            app.Dispose();

            app = HttpApp.Open(path);
            await using var recovered = await TestServer.Start(app);
            var recoveredDigest = await client.GetAsync(recovered.Url + "v1/digest");
            using var recoveredJson = JsonDocument.Parse(await recoveredDigest.Content.ReadAsByteArrayAsync());
            Assert.Equal(digest, recoveredJson.RootElement.GetProperty("digest").GetString());
            var duplicate = await client.PostAsync(recovered.Url + "v1/commands", new StringContent(command, Encoding.UTF8, "application/json"));
            using var duplicateJson = JsonDocument.Parse(await duplicate.Content.ReadAsByteArrayAsync());
            Assert.Equal(3, duplicateJson.RootElement.GetProperty("line").GetInt64());
            Assert.Equal("3,p1,DUPLICATE", Assert.Single(duplicateJson.RootElement.GetProperty("events").EnumerateArray())
                .GetProperty("event").GetString());
            await recovered.Stop();
            app.Dispose();
        }
        finally
        {
            try { await server.Stop(); } catch (HttpListenerException) { }
            try { app.Dispose(); } catch (ObjectDisposedException) { }
            File.Delete(path);
        }
    }

    [Fact]
    public async Task ConcurrentPostsAreSerializedThroughTheJournal()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        var app = HttpApp.Open(path, ConfigLine(1000));
        await using var server = await TestServer.Start(app);
        using var client = new HttpClient();
        try
        {
            var requests = Enumerable.Range(0, 32).Select(i =>
            {
                var body = FormattableString.Invariant($"{{\"type\":\"pay\",\"id\":\"p-{i}\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\"}}");
                return client.PostAsync(server.Url + "v1/commands", new StringContent(body, Encoding.UTF8, "application/json"));
            });
            var responses = await Task.WhenAll(requests);
            Assert.All(responses, response => Assert.Equal(HttpStatusCode.OK, response.StatusCode));
            var account = await client.GetAsync(server.Url + "v1/accounts/EUR/A");
            using var result = JsonDocument.Parse(await account.Content.ReadAsByteArrayAsync());
            Assert.Equal(968, result.RootElement.GetProperty("balance").GetInt64());
        }
        finally
        {
            await server.Stop();
            app.Dispose();
            File.Delete(path);
        }
    }

    private static byte[] ConfigLine(int balance) => Encoding.UTF8.GetBytes(FormattableString.Invariant(
        $"{{\"type\":\"config\",\"queuePolicy\":\"fifo\",\"cycleEvery\":0,\"maxAmount\":1000000000000,\"maxPending\":1000000,\"currencies\":[\"EUR\"],\"participants\":[{{\"id\":\"A\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":{balance},\"creditLine\":0,\"urgentReserve\":0,\"maxPayment\":0,\"dailyCap\":0}}]}},{{\"id\":\"B\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":0,\"creditLine\":0,\"urgentReserve\":0,\"maxPayment\":0,\"dailyCap\":0}}]}}]}}"));

    private sealed class TestServer(HttpListener listener, Task acceptLoop, string url) : IAsyncDisposable
    {
        private int _stopped;
        public string Url { get; } = url;
        public static async Task<TestServer> Start(HttpApp app)
        {
            using var socket = new TcpListener(IPAddress.Loopback, 0);
            socket.Start();
            var port = ((IPEndPoint)socket.LocalEndpoint).Port;
            socket.Stop();
            var listener = new HttpListener();
            var url = $"http://127.0.0.1:{port}/";
            listener.Prefixes.Add(url);
            listener.Start();
            var handlers = new ConcurrentBag<Task>();
            var accept = Task.Run(async () =>
            {
                while (listener.IsListening)
                {
                    HttpListenerContext context;
                    try { context = await listener.GetContextAsync(); }
                    catch (HttpListenerException) { break; }
                    catch (ObjectDisposedException) { break; }
                    handlers.Add(app.HandleAsync(context));
                }
                await Task.WhenAll(handlers);
            });
            await Task.Delay(10);
            return new TestServer(listener, accept, url);
        }

        public async Task Stop()
        {
            if (Interlocked.Exchange(ref _stopped, 1) != 0) return;
            try { if (listener.IsListening) listener.Stop(); }
            catch (ObjectDisposedException) { }
            await acceptLoop;
            listener.Close();
        }

        public async ValueTask DisposeAsync() => await Stop();
    }
}
