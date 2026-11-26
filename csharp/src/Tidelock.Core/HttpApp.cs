using System.Net;
using System.Text.Json;

namespace Tidelock.Core;

public sealed class HttpApp : IDisposable
{
    private static readonly JsonSerializerOptions JsonOptions = new(JsonSerializerDefaults.Web);
    private readonly object _sync = new();
    private readonly CommandJournal _journal;
    private readonly Action? _onFailure;
    private SettlementEngine _engine = null!;
    private long _line;
    private bool _failed;

    private HttpApp(CommandJournal journal, Action? onFailure, SettlementEngine engine, long line)
    {
        _journal = journal;
        _onFailure = onFailure;
        _engine = engine;
        _line = line;
    }

    public static HttpApp Open(string journalPath, byte[]? configLine = null, Action? onFailure = null)
    {
        if (configLine is { Length: > CommandJournal.MaxRecordBytes })
            throw new FormatException("configuration exceeds the 65,536-byte journal limit");
        Config? config = null;
        SettlementEngine? engine = null;
        byte[]? recordedConfig = null;
        var journal = CommandJournal.Open(journalPath, (ordinal, payload) =>
        {
            if (ordinal == 1)
            {
                config = Config.Parse(payload);
                recordedConfig = (byte[])payload.Clone();
                engine = new SettlementEngine(config);
                return;
            }
            if (engine is null) throw new InvalidDataException("journal does not start with a configuration");
            if (payload.Contains((byte)'\n') || IsBlank(payload))
                throw new InvalidDataException($"journal record {ordinal} is not one non-blank command line");
            engine.Process(ordinal, payload);
        }, out var count);
        if (count > 0)
        {
            if (configLine is not null && !configLine.AsSpan().SequenceEqual(recordedConfig))
            {
                journal.Dispose();
                throw new InvalidDataException("provided configuration differs from the journal");
            }
            return new HttpApp(journal, onFailure, engine!, count);
        }
        if (configLine is null)
        {
            journal.Dispose();
            throw new InvalidOperationException("a configuration is required for a new journal");
        }
        if (configLine.Contains((byte)'\n') || IsBlank(configLine))
        {
            journal.Dispose();
            throw new FormatException("configuration must be one non-blank JSON line");
        }
        config = Config.Parse(configLine);
        try { journal.Append(configLine); }
        catch
        {
            journal.Dispose();
            throw;
        }
        return new HttpApp(journal, onFailure, new SettlementEngine(config), 1);
    }

    public bool IsFailed
    {
        get { lock (_sync) return _failed; }
    }

    public void Dispose() => _journal.Dispose();

    public async Task HandleAsync(HttpListenerContext context)
    {
        var stop = false;
        try
        {
            var request = context.Request;
            var path = request.Url?.AbsolutePath ?? "/";
            if (request.HttpMethod == "POST" && path == "/v1/commands")
                stop = await Post(context).ConfigureAwait(false);
            else if (request.HttpMethod == "GET" && path == "/healthz")
                await Health(context.Response).ConfigureAwait(false);
            else if (request.HttpMethod == "GET" && path == "/v1/digest")
                await Digest(context.Response).ConfigureAwait(false);
            else if (request.HttpMethod == "GET" && path.StartsWith("/v1/payments/", StringComparison.Ordinal))
                await Payment(context.Response, path["/v1/payments/".Length..]).ConfigureAwait(false);
            else if (request.HttpMethod == "GET" && path.StartsWith("/v1/accounts/", StringComparison.Ordinal))
            {
                var parts = path["/v1/accounts/".Length..].Split('/');
                if (parts.Length == 2 && parts.All(part => part.Length > 0))
                    await Account(context.Response, parts[0], parts[1]).ConfigureAwait(false);
                else await WriteError(context.Response, 404, "not found").ConfigureAwait(false);
            }
            else await WriteError(context.Response, 404, "not found").ConfigureAwait(false);
        }
        catch (HttpListenerException) { }
        catch (IOException) { }
        finally
        {
            try { context.Response.Close(); } catch (HttpListenerException) { }
        }
        if (stop && _onFailure is not null) _onFailure();
    }

    private async Task<bool> Post(HttpListenerContext context)
    {
        var request = context.Request;
        if (request.ContentLength64 > CommandJournal.MaxRecordBytes)
        {
            await WriteError(context.Response, 413, "request body exceeds 65536 bytes").ConfigureAwait(false);
            return false;
        }
        var body = await ReadBody(request.InputStream, CommandJournal.MaxRecordBytes + 1).ConfigureAwait(false);
        if (body.Length > CommandJournal.MaxRecordBytes)
        {
            await WriteError(context.Response, 413, "request body exceeds 65536 bytes").ConfigureAwait(false);
            return false;
        }
        if (body.Length > 0 && body[^1] == '\n') body = body[..^1];
        if (body.Contains((byte)'\n') || IsBlank(body))
        {
            await WriteError(context.Response, 400, "body must contain one non-blank command line").ConfigureAwait(false);
            return false;
        }

        object result;
        var status = 200;
        var stop = false;
        lock (_sync)
        {
            if (_failed)
            {
                status = 503;
                result = new ErrorResponse("service is stopping after a journal failure");
            }
            else if (_line == long.MaxValue)
            {
                status = 503;
                result = new ErrorResponse("command sequence is exhausted");
            }
            else
            {
                try
                {
                    _journal.Append(body);
                    _line++;
                    var events = _engine.ProcessCapture(_line, body);
                    result = new CommandResponse(_line, events);
                }
                catch (Exception)
                {
                    _failed = true;
                    status = 503;
                    stop = true;
                    result = new ErrorResponse("journal failure; service is stopping");
                }
            }
        }
        await WriteJson(context.Response, status, result).ConfigureAwait(false);
        return stop;
    }

    private async Task Health(HttpListenerResponse response)
    {
        object result;
        var status = 200;
        lock (_sync)
        {
            if (_failed)
            {
                status = 503;
                result = new ErrorResponse("service is stopping after a journal failure");
            }
            else result = new HealthResponse("ok");
        }
        await WriteJson(response, status, result).ConfigureAwait(false);
    }

    private async Task Digest(HttpListenerResponse response)
    {
        DigestResponse? result = null;
        lock (_sync)
        {
            if (!_failed) result = new DigestResponse(_engine.Digest(), _engine.Lines());
        }
        if (result is null) await WriteError(response, 503, "service is stopping after a journal failure").ConfigureAwait(false);
        else await WriteJson(response, 200, result).ConfigureAwait(false);
    }

    private async Task Payment(HttpListenerResponse response, string id)
    {
        PaymentResponse? result = null;
        lock (_sync)
        {
            if (!_failed)
            {
                var (status, reason, found) = _engine.PaymentStatus(id);
                if (found) result = new PaymentResponse(id, status, reason);
                else result = new PaymentResponse("", "", "");
            }
        }
        if (result is null) await WriteError(response, 503, "service is stopping after a journal failure").ConfigureAwait(false);
        else if (result.Id.Length == 0) await WriteError(response, 404, "payment not found").ConfigureAwait(false);
        else await WriteJson(response, 200, result).ConfigureAwait(false);
    }

    private async Task Account(HttpListenerResponse response, string currency, string participant)
    {
        (long Balance, bool Found)? result = null;
        lock (_sync)
        {
            if (!_failed) result = _engine.Balance(currency, participant);
        }
        if (result is null) await WriteError(response, 503, "service is stopping after a journal failure").ConfigureAwait(false);
        else if (!result.Value.Found) await WriteError(response, 404, "account not found").ConfigureAwait(false);
        else await WriteJson(response, 200, new AccountResponse(result.Value.Balance)).ConfigureAwait(false);
    }

    private static async Task<byte[]> ReadBody(Stream input, int limit)
    {
        using var output = new MemoryStream();
        var buffer = new byte[8192];
        while (output.Length < limit)
        {
            var count = await input.ReadAsync(buffer.AsMemory(0, Math.Min(buffer.Length, limit - (int)output.Length)))
                .ConfigureAwait(false);
            if (count == 0) break;
            output.Write(buffer, 0, count);
        }
        return output.ToArray();
    }

    private static bool IsBlank(ReadOnlySpan<byte> line)
    {
        foreach (var value in line)
            if (value is not ((byte)' ') and not ((byte)'\t') and not ((byte)'\r')) return false;
        return true;
    }

    private static async Task WriteError(HttpListenerResponse response, int status, string message) =>
        await WriteJson(response, status, new ErrorResponse(message)).ConfigureAwait(false);

    private static async Task WriteJson(HttpListenerResponse response, int status, object value)
    {
        var json = JsonSerializer.SerializeToUtf8Bytes(value, JsonOptions);
        var body = new byte[json.Length + 1];
        json.CopyTo(body, 0);
        body[^1] = (byte)'\n';
        response.StatusCode = status;
        response.ContentType = "application/json";
        response.ContentLength64 = body.Length;
        await response.OutputStream.WriteAsync(body).ConfigureAwait(false);
    }

    private sealed record ErrorResponse(string Error);
    private sealed record HealthResponse(string Status);
    private sealed record DigestResponse(string Digest, ulong Lines);
    private sealed record PaymentResponse(string Id, string Status, string Reason);
    private sealed record AccountResponse(long Balance);
    private sealed record CommandResponse(long Line, IReadOnlyList<Event> Events);
}
