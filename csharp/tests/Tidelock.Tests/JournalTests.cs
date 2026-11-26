using System.Buffers.Binary;
using System.Text;
using Tidelock.Core;
using Xunit;

namespace Tidelock.Tests;

public sealed class JournalTests
{
    [Fact]
    public void AppendUsesLittleEndianLengthAndCrc32C()
    {
        var stream = new MemoryStream();
        using var journal = CommandJournal.ForTest(stream, () => { });
        journal.Append("123456789"u8);
        var bytes = stream.ToArray();
        Assert.Equal(9U, BinaryPrimitives.ReadUInt32LittleEndian(bytes));
        Assert.Equal(0xE3069283U, BinaryPrimitives.ReadUInt32LittleEndian(bytes.AsSpan(4)));
        Assert.Equal(Crc32C(bytes.AsSpan(0, 8)), BinaryPrimitives.ReadUInt32LittleEndian(bytes.AsSpan(8)));
        Assert.Equal("123456789", Encoding.ASCII.GetString(bytes.AsSpan(12)));
    }

    [Fact]
    public void OpenReplaysAndTruncatesAllowedFinalTails()
    {
        var valid = Frame("config"u8);
        var tails = new Dictionary<string, byte[]>
        {
            ["partial header"] = [1, 2, 3],
            ["partial payload"] = Frame("abc"u8)[..^2],
            ["bad final checksum"] = BadPayloadFrame("x"u8),
            ["zero tail"] = new byte[12],
            ["short nonzero header"] = [7, 0, 0]
        };
        foreach (var (name, tail) in tails)
        {
            var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
            try
            {
                File.WriteAllBytes(path, JournalFile(valid, tail));
                var replayed = new List<byte[]>();
                using (var journal = CommandJournal.Open(path, (_, payload) => replayed.Add(payload), out var count))
                {
                    Assert.Equal(1, count);
                    Assert.Single(replayed);
                    Assert.Equal("config", Encoding.ASCII.GetString(replayed[0]));
                }
                Assert.Equal(JournalFile(valid), File.ReadAllBytes(path));
            }
            finally { File.Delete(path); }
        }
    }

    [Fact]
    public void MiddleCorruptionFailsWithoutChangingTheFile()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        try
        {
            var bytes = JournalFile(Frame("first"u8), Frame("second"u8));
            bytes[8 + 4] ^= 0xff;
            File.WriteAllBytes(path, bytes);
            Assert.Throws<InvalidDataException>(() => CommandJournal.Open(path, (_, _) => { }, out _));
            Assert.Equal(bytes, File.ReadAllBytes(path));
        }
        finally { File.Delete(path); }
    }

    [Fact]
    public void BadChecksumWithFollowingDataIsCorruption()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        try
        {
            var bad = BadPayloadFrame("bad"u8);
            var bytes = JournalFile(Frame("first"u8), bad).Append((byte)0).ToArray();
            File.WriteAllBytes(path, bytes);
            Assert.Throws<InvalidDataException>(() => CommandJournal.Open(path, (_, _) => { }, out _));
            Assert.Equal(bytes, File.ReadAllBytes(path));
        }
        finally { File.Delete(path); }
    }

    [Fact]
    public void CorruptLengthHeaderDoesNotTruncateFollowingCommands()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        try
        {
            var config = Frame("config"u8);
            var bytes = JournalFile(config, Frame("command one"u8), Frame("command two"u8));
            var firstCommand = 8 + config.Length;
            BinaryPrimitives.WriteUInt32LittleEndian(bytes.AsSpan(firstCommand), (uint)(CommandJournal.MaxRecordBytes - 1));
            File.WriteAllBytes(path, bytes);
            Assert.Throws<InvalidDataException>(() => CommandJournal.Open(path, (_, _) => { }, out _));
            Assert.Equal(bytes, File.ReadAllBytes(path));
        }
        finally { File.Delete(path); }
    }

    [Fact]
    public void SecondOpenRejectsAnAlreadyOwnedJournal()
    {
        var path = Path.Combine(Path.GetTempPath(), $"tidelock-{Guid.NewGuid():N}.journal");
        try
        {
            using var first = CommandJournal.Open(path, (_, _) => { }, out _);
            Assert.Throws<IOException>(() => CommandJournal.Open(path, (_, _) => { }, out _));
        }
        finally { File.Delete(path); }
    }

    [Fact]
    public void WriteAndFlushFailuresFailStopTheHandle()
    {
        using (var journal = CommandJournal.ForTest(new FailingStream(), () => { }))
        {
            Assert.Throws<IOException>(() => journal.Append("first"u8));
            Assert.Throws<IOException>(() => journal.Append("retry"u8));
        }
        using (var journal = CommandJournal.ForTest(new MemoryStream(), () => throw new IOException("sync failed")))
        {
            Assert.Throws<IOException>(() => journal.Append("first"u8));
            Assert.Throws<IOException>(() => journal.Append("retry"u8));
        }
    }

    [Fact]
    public void AppendRejectsEmptyAndOversizedRecords()
    {
        using var journal = CommandJournal.ForTest(new MemoryStream(), () => { });
        Assert.Throws<ArgumentOutOfRangeException>(() => journal.Append(ReadOnlySpan<byte>.Empty));
        Assert.Throws<ArgumentOutOfRangeException>(() => journal.Append(new byte[CommandJournal.MaxRecordBytes + 1]));
    }

    private static byte[] Frame(ReadOnlySpan<byte> payload)
    {
        using var stream = new MemoryStream();
        using var journal = CommandJournal.ForTest(stream, () => { });
        journal.Append(payload);
        return stream.ToArray();
    }

    private static byte[] BadPayloadFrame(ReadOnlySpan<byte> payload)
    {
        var bytes = Frame(payload);
        bytes[^1] ^= 1;
        return bytes;
    }

    private static byte[] JournalFile(params byte[][] records)
    {
        using var stream = new MemoryStream();
        stream.Write("TIDEJNL1"u8);
        foreach (var record in records) stream.Write(record);
        return stream.ToArray();
    }

    private static uint Crc32C(ReadOnlySpan<byte> bytes)
    {
        var crc = uint.MaxValue;
        foreach (var value in bytes)
        {
            crc ^= value;
            for (var bit = 0; bit < 8; bit++) crc = (crc >> 1) ^ ((crc & 1) == 1 ? 0x82F63B78U : 0);
        }
        return ~crc;
    }

    private sealed class FailingStream : MemoryStream
    {
        public override void Write(ReadOnlySpan<byte> buffer) => throw new IOException("write failed");
    }
}
