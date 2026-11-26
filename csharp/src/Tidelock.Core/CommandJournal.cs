using System.Buffers.Binary;
using System.Runtime.InteropServices;

namespace Tidelock.Core;

internal sealed class CommandJournal : IDisposable
{
    public const int MaxRecordBytes = 65_536;
    private const int FileHeaderBytes = 8;
    private const int RecordHeaderBytes = 12;
    private const uint CrcPolynomial = 0x82F63B78;
    private static readonly byte[] FileHeader = "TIDEJNL1"u8.ToArray();
    private readonly Stream _stream;
    private readonly Action _durableFlush;
    private bool _failed;

    private CommandJournal(Stream stream, Action durableFlush)
    {
        _stream = stream;
        _durableFlush = durableFlush;
    }

    public static CommandJournal Open(string path, Action<long, byte[]> replay, out long count)
    {
        var share = OperatingSystem.IsWindows() ? FileShare.None : FileShare.ReadWrite;
        var file = new FileStream(path, FileMode.OpenOrCreate, FileAccess.ReadWrite, share,
            64 * 1024, FileOptions.WriteThrough);
        try
        {
            if (!OperatingSystem.IsWindows() && Flock(file.SafeFileHandle.DangerousGetHandle().ToInt32(), 2 | 4) != 0)
                throw new IOException($"journal is already owned or could not be locked (errno {Marshal.GetLastPInvokeError()})");
            if (!OperatingSystem.IsWindows()) File.SetUnixFileMode(path, UnixFileMode.UserRead | UnixFileMode.UserWrite);
            PrepareFile(file);
            var (records, validEnd, truncate) = Scan(file);
            if (truncate)
            {
                file.SetLength(validEnd);
                file.Flush(flushToDisk: true);
            }
            file.Position = FileHeaderBytes;
            for (long ordinal = 1; ordinal <= records; ordinal++)
            {
                var header = ReadExactly(file, RecordHeaderBytes);
                var length = checked((int)BinaryPrimitives.ReadUInt32LittleEndian(header));
                var payload = ReadExactly(file, length);
                replay(ordinal, payload);
            }
            file.Position = validEnd;
            count = records;
            return new CommandJournal(file, () => file.Flush(flushToDisk: true));
        }
        catch
        {
            file.Dispose();
            throw;
        }
    }

    [DllImport("libc", EntryPoint = "flock", SetLastError = true)]
    private static extern int Flock(int fd, int operation);

    private static void PrepareFile(FileStream file)
    {
        if (file.Length == 0)
        {
            file.Position = 0;
            file.Write(FileHeader);
            file.Flush(flushToDisk: true);
            return;
        }
        if (file.Length < FileHeaderBytes)
        {
            file.Position = 0;
            var partial = ReadExactly(file, (int)file.Length);
            if (!partial.AsSpan().SequenceEqual(FileHeader.AsSpan(0, partial.Length)))
                throw new InvalidDataException("journal has an invalid file header");
            file.SetLength(0);
            file.Position = 0;
            file.Write(FileHeader);
            file.Flush(flushToDisk: true);
            return;
        }
        file.Position = 0;
        if (!ReadExactly(file, FileHeaderBytes).AsSpan().SequenceEqual(FileHeader))
            throw new InvalidDataException("journal has an invalid file header");
    }

    internal static CommandJournal ForTest(Stream stream, Action durableFlush) =>
        new(stream, durableFlush);

    public void Append(ReadOnlySpan<byte> payload)
    {
        if (_failed) throw new IOException("journal is fail-stopped after an earlier write or flush error");
        if (payload.Length is < 1 or > MaxRecordBytes)
            throw new ArgumentOutOfRangeException(nameof(payload), "journal record must be 1..65,536 bytes");
        var frame = new byte[RecordHeaderBytes + payload.Length];
        BinaryPrimitives.WriteUInt32LittleEndian(frame, (uint)payload.Length);
        BinaryPrimitives.WriteUInt32LittleEndian(frame.AsSpan(4), Crc32C(payload));
        BinaryPrimitives.WriteUInt32LittleEndian(frame.AsSpan(8), Crc32C(frame.AsSpan(0, 8)));
        payload.CopyTo(frame.AsSpan(RecordHeaderBytes));
        try
        {
            _stream.Write(frame);
            _durableFlush();
        }
        catch
        {
            _failed = true;
            throw;
        }
    }

    public void Dispose() => _stream.Dispose();

    private static (long Records, long ValidEnd, bool Truncate) Scan(FileStream file)
    {
        var end = file.Length;
        var position = (long)FileHeaderBytes;
        var records = 0L;
        while (position < end)
        {
            var remaining = end - position;
            if (remaining < RecordHeaderBytes) return (records, position, true);
            file.Position = position;
            var header = ReadExactly(file, RecordHeaderBytes);
            var length = BinaryPrimitives.ReadUInt32LittleEndian(header);
            var expectedCrc = BinaryPrimitives.ReadUInt32LittleEndian(header.AsSpan(4));
            var expectedHeaderCrc = BinaryPrimitives.ReadUInt32LittleEndian(header.AsSpan(8));
            if (length == 0 && AllZero(file, position, end)) return (records, position, true);
            if (Crc32C(header.AsSpan(0, 8)) != expectedHeaderCrc)
                throw new InvalidDataException($"journal corruption at byte {position}: header checksum mismatch");
            if (length is 0 or > MaxRecordBytes)
                throw new InvalidDataException($"journal corruption at byte {position}: invalid record length {length}");
            var frameBytes = RecordHeaderBytes + (long)length;
            if (remaining < frameBytes) return (records, position, true);
            var payload = ReadExactly(file, (int)length);
            if (Crc32C(payload) != expectedCrc)
            {
                if (position + frameBytes == end) return (records, position, true);
                throw new InvalidDataException($"journal corruption at byte {position}: checksum mismatch");
            }
            position += frameBytes;
            records++;
        }
        return (records, end, false);
    }

    private static bool AllZero(FileStream file, long start, long end)
    {
        var position = start;
        var buffer = new byte[4096];
        while (position < end)
        {
            var count = (int)Math.Min(buffer.Length, end - position);
            file.Position = position;
            var bytesRead = file.Read(buffer, 0, count);
            if (bytesRead != count) return false;
            if (buffer.AsSpan(0, count).IndexOfAnyExcept((byte)0) >= 0) return false;
            position += count;
        }
        return true;
    }

    private static byte[] ReadExactly(Stream stream, int count)
    {
        var bytes = new byte[count];
        stream.ReadExactly(bytes);
        return bytes;
    }

    private static uint Crc32C(ReadOnlySpan<byte> bytes)
    {
        var crc = uint.MaxValue;
        foreach (var value in bytes)
        {
            crc ^= value;
            for (var bit = 0; bit < 8; bit++) crc = (crc >> 1) ^ ((crc & 1) == 1 ? CrcPolynomial : 0);
        }
        return ~crc;
    }
}
