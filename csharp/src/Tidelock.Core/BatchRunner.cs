using System.Buffers;

namespace Tidelock.Core;

public sealed class LineReader
{
    private readonly Stream _input;

    public LineReader(Stream input) => _input = input is BufferedStream ? input : new BufferedStream(input);

    // Reads the next non-blank line, retaining at most 65,537 bytes. The
    // extra byte lets stage 1 identify an oversized command without buffering it.
    public byte[]? Next()
    {
        while (true)
        {
            var line = ArrayPool<byte>.Shared.Rent(Limits.MaxLineBytes + 1);
            var length = 0;
            var nonBlank = false;
            var eof = false;
            try
            {
                while (true)
                {
                    var value = _input.ReadByte();
                    if (value < 0) { eof = true; break; }
                    if (value == '\n') break;
                    if (value is not (' ' or '\t' or '\r')) nonBlank = true;
                    if (length < Limits.MaxLineBytes + 1) line[length++] = (byte)value;
                }
                if (nonBlank) return line.AsSpan(0, length).ToArray();
                if (eof) return null;
            }
            finally { ArrayPool<byte>.Shared.Return(line); }
        }
    }

    public byte[]? Config() => Next();
}

public static class BatchRunner
{
    public static SettlementEngine Run(Stream input, bool keepDump = true)
    {
        var reader = new LineReader(input);
        var configLine = reader.Config() ?? throw new FormatException("input is missing a configuration line");
        var engine = new SettlementEngine(Config.Parse(configLine), keepDump);
        long line = 1;
        while (reader.Next() is { } command) engine.Process(++line, command);
        return engine;
    }
}
