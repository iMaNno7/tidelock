using System.Security.Cryptography;
using System.Text;
using System.Text.Json.Serialization;

namespace Tidelock.Core;

public sealed record Event([property: JsonPropertyName("stream")] string Stream,
    [property: JsonPropertyName("event")] string Text);

internal sealed class CanonicalStream(string name, bool keepDump)
{
    private readonly IncrementalHash _hash = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
    private readonly StringBuilder? _dump = keepDump ? new StringBuilder() : null;
    private List<Event>? _capture;

    public string Name { get; } = name;
    public ulong Lines { get; private set; }

    public void Capture(List<Event>? target) => _capture = target;

    public void Emit(string text)
    {
        var bytes = Encoding.UTF8.GetBytes(text + "\n");
        _hash.AppendData(bytes);
        _dump?.Append(text).Append('\n');
        _capture?.Add(new Event(Name, text));
        Lines++;
    }

    public string Sum()
    {
        Span<byte> digest = stackalloc byte[32];
        if (!_hash.TryGetCurrentHash(digest, out var written)) throw new CryptographicException("SHA-256 snapshot failed");
        return Convert.ToHexString(digest[..written]).ToLowerInvariant();
    }

    public string Dump() => _dump?.ToString() ?? throw new InvalidOperationException("dump retention is disabled");
}
