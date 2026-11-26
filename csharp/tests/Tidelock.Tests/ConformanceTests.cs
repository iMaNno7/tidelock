using System.Text;
using Tidelock.Core;
using Xunit;

namespace Tidelock.Tests;

public sealed class ConformanceTests
{
    [Fact]
    public void SharedGoldenFixturesMatchExactly()
    {
        var root = FindRepositoryRoot();
        var cases = Directory.GetDirectories(Path.Combine(root, "conformance", "cases"))
            .Order(StringComparer.Ordinal).ToArray();
        Assert.NotEmpty(cases);
        foreach (var directory in cases)
        {
            var input = File.ReadAllBytes(Path.Combine(directory, "input.jsonl"));
            var meaningful = ReadNonBlankLines(input);
            var config = Config.Parse(meaningful[0]);
            var engine = new SettlementEngine(config, keepDump: true);
            for (var i = 1; i < meaningful.Count; i++) engine.Process(i + 1, meaningful[i]);
            var expected = File.ReadAllBytes(Path.Combine(directory, "expected.txt"));
            Assert.True(expected.AsSpan().SequenceEqual(engine.Dump()),
                $"{Path.GetFileName(directory)} ({meaningful.Count} input lines, {engine.Lines()} events, d10={engine.PaymentStatus("d10")}) differed from its hand-derived dump\n{Encoding.UTF8.GetString(engine.Dump())}");
        }
    }

    [Theory]
    [InlineData("{\"type\":\"config\",\"type\":\"config\"}")]
    [InlineData("{\"type\":\"config\",\"\\u0074ype\":\"config\"}")]
    [InlineData("{\"type\":\"config\",\"unknown\":1}")]
    [InlineData("{\"type\":\"config\",}")]
    [InlineData("{\"type\":\"config\"} false")]
    public void ConfigRejectsDuplicateUnknownAndMalformedJson(string json)
    {
        Assert.ThrowsAny<Exception>(() => Config.Parse(Encoding.UTF8.GetBytes(json)));
    }

    [Fact]
    public void ConfigRejectsIntegersOutsideInt64AndOversizedLines()
    {
        var json = "{\"type\":\"config\",\"queuePolicy\":\"fifo\",\"cycleEvery\":0,\"maxAmount\":9223372036854775808,\"maxPending\":1,\"currencies\":[],\"participants\":[]}";
        Assert.ThrowsAny<Exception>(() => Config.Parse(Encoding.UTF8.GetBytes(json)));
        Assert.ThrowsAny<Exception>(() => Config.Parse(new byte[Limits.MaxLineBytes + 1]));
    }

    [Fact]
    public void AccountQueuePolicyInheritsAndOverridesGlobalPolicy()
    {
        var inherited = Config.Parse(Encoding.UTF8.GetBytes(AccountPolicyConfig("bypass", null)));
        var overridden = Config.Parse(Encoding.UTF8.GetBytes(AccountPolicyConfig("bypass", "\"fifo\"")));
        Assert.Equal(QueuePolicy.Bypass, inherited.Currencies[0].Accounts[0].Policy);
        Assert.Equal(QueuePolicy.Fifo, overridden.Currencies[0].Accounts[0].Policy);
    }

    [Theory]
    [InlineData("null")]
    [InlineData("17")]
    [InlineData("\"other\"")]
    public void AccountQueuePolicyRejectsNullWrongTypesAndUnknownValues(string value)
    {
        Assert.ThrowsAny<Exception>(() => Config.Parse(Encoding.UTF8.GetBytes(AccountPolicyConfig("fifo", value))));
    }

    [Theory]
    [InlineData("{\"type\":\"reprioritize\",\"target\":\"p-1\"}")]
    [InlineData("{\"type\":\"reprioritize\",\"priority\":\"urgent\"}")]
    [InlineData("{\"type\":\"reprioritize\",\"target\":\"p-1\",\"priority\":null}")]
    [InlineData("{\"type\":\"reprioritize\",\"target\":\"p-1\",\"priority\":\"high\"}")]
    [InlineData("{\"type\":\"reprioritize\",\"target\":\"p-1\",\"priority\":\"urgent\",\"id\":\"x\"}")]
    public void ReprioritizeRejectsMalformedCommands(string command)
    {
        var config = Config.Parse(Encoding.UTF8.GetBytes(TestConfig("fifo", 0, 100)));
        var engine = new SettlementEngine(config, keepDump: true);
        engine.Process(2, Encoding.UTF8.GetBytes(command));
        Assert.Contains("2,-,SCHEMA\n", Encoding.UTF8.GetString(engine.Dump()));
    }

    [Fact]
    public void ReprioritizeDoesNotTriggerAnotherCycle()
    {
        var config = Config.Parse(Encoding.UTF8.GetBytes(TestConfig("fifo", 1, 100)));
        var engine = new SettlementEngine(config, keepDump: true);
        engine.Process(2, "{\"type\":\"pay\",\"id\":\"p\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":151,\"priority\":\"normal\"}"u8);
        Assert.Equal(1UL, engine.Stats().Cycles);
        engine.Process(3, "{\"type\":\"reprioritize\",\"target\":\"p\",\"priority\":\"urgent\"}"u8);
        Assert.Equal(1UL, engine.Stats().Cycles);
    }

    [Fact]
    public void AfterAllRejectsInvalidPrerequisiteLists()
    {
        var malformed = new[]
        {
            "[]", "[\"p0\",\"p0\"]", "[null]", "[\"bad id\"]"
        };
        var commands = malformed.Select(value =>
            "{\"type\":\"pay\",\"id\":\"x\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\",\"afterAll\":" + value + "}")
            .Append("{\"type\":\"pay\",\"id\":\"x\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\",\"after\":\"p0\",\"afterAll\":[\"p1\"]}")
            .ToList();
        var seventeen = string.Join(',', Enumerable.Range(0, 17).Select(index => $"\"p{index}\""));
        commands.Add("{\"type\":\"pay\",\"id\":\"x\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\",\"afterAll\":[" + seventeen + "]}");
        foreach (var command in commands)
        {
            var config = Config.Parse(Encoding.UTF8.GetBytes(TestConfig("fifo", 0, 100)));
            var engine = new SettlementEngine(config, keepDump: true);
            engine.Process(2, Encoding.UTF8.GetBytes(command));
            Assert.Contains("2,-,SCHEMA\n", Encoding.UTF8.GetString(engine.Dump()));
        }
        var sixteen = string.Join(',', Enumerable.Range(0, 16).Select(index => $"\"p{index}\""));
        var validAtLimit = "{\"type\":\"pay\",\"id\":\"x\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\",\"afterAll\":[" + sixteen + "]}";
        var atLimitEngine = new SettlementEngine(Config.Parse(Encoding.UTF8.GetBytes(TestConfig("fifo", 0, 100))), keepDump: true);
        atLimitEngine.Process(2, Encoding.UTF8.GetBytes(validAtLimit));
        Assert.Contains("reject,x,UNKNOWN_DEPENDENCY\n", Encoding.UTF8.GetString(atLimitEngine.Dump()));
    }

    [Fact]
    public void BatchRunnerSkipsBlankLinesBeyondTheCommandLimit()
    {
        var input = TestConfig("fifo", 0, 100) + "\n" + new string(' ', Limits.MaxLineBytes + 100) +
            "\nnot json\n\t\r\n{\"type\":\"eod\",\"day\":1}\n";
        var engine = BatchRunner.Run(new MemoryStream(Encoding.UTF8.GetBytes(input)));
        var dump = Encoding.UTF8.GetString(engine.Dump());
        Assert.Contains("2,-,SCHEMA\n", dump);
        Assert.Contains("eod,1\n", dump);
        Assert.DoesNotContain("3,-,SCHEMA", dump);
    }

    [Fact]
    public void RandomizedScenariosPreserveBalancesFloorsAndDeterminism()
    {
        for (var seed = 1; seed <= 24; seed++)
        {
            var first = RunScenario(seed);
            var second = RunScenario(seed);
            Assert.True(first.AsSpan().SequenceEqual(second));
        }
    }

    [Fact]
    public void ConcurrentCommandsAndSnapshotsAreSafe()
    {
        var config = Config.Parse(Encoding.UTF8.GetBytes(TestConfig("fifo", 0, 1000)));
        var engine = new SettlementEngine(config);
        Parallel.For(0, 64, i =>
        {
            var line = FormattableString.Invariant($"{{\"type\":\"pay\",\"id\":\"p-{i}\",\"day\":1,\"currency\":\"EUR\",\"from\":\"A\",\"to\":\"B\",\"amount\":1,\"priority\":\"normal\"}}");
            engine.Process(i + 2, Encoding.UTF8.GetBytes(line));
            _ = engine.Digest();
            _ = engine.Balance("EUR", "A");
        });
        Assert.Equal(936, engine.Balance("EUR", "A").Balance);
        Assert.Equal(64UL, engine.Lines());
    }

    private static byte[] RunScenario(int seed)
    {
        var policy = seed % 2 == 0 ? "bypass" : "fifo";
        var config = Config.Parse(Encoding.UTF8.GetBytes(TestConfig(policy, seed % 5, 100)));
        var engine = new SettlementEngine(config, keepDump: true);
        var random = new Random(seed);
        var participants = new[] { "A", "B", "C", "D", "E" };
        var prior = new List<string>();
        var day = 1;
        var line = 1L;
        for (var i = 0; i < 250; i++)
        {
            if (i > 0 && i % 70 == 0)
            {
                engine.Process(++line, Encoding.UTF8.GetBytes(FormattableString.Invariant($"{{\"type\":\"eod\",\"day\":{day}}}")));
                day++;
                CheckInvariants(engine);
            }
            var from = random.Next(participants.Length);
            var to = (from + 1 + random.Next(participants.Length - 1)) % participants.Length;
            var id = $"r-{i}";
            var after = "";
            var dependencyMode = random.Next(4);
            if (prior.Count > 0 && dependencyMode == 0)
                after = $",\"after\":\"{prior[random.Next(prior.Count)]}\"";
            else if (prior.Count > 1 && dependencyMode == 1)
            {
                var first = random.Next(prior.Count);
                var second = random.Next(prior.Count - 1);
                if (second >= first) second++;
                after = $",\"afterAll\":[\"{prior[first]}\",\"{prior[second]}\"]";
            }
            var priority = random.Next(2) == 0 ? "normal" : "urgent";
            var command = FormattableString.Invariant($"{{\"type\":\"pay\",\"id\":\"{id}\",\"day\":{day},\"currency\":\"EUR\",\"from\":\"{participants[from]}\",\"to\":\"{participants[to]}\",\"amount\":{1 + random.Next(200)},\"priority\":\"{priority}\"{after}}}");
            engine.Process(++line, Encoding.UTF8.GetBytes(command));
            prior.Add(id);
            if (random.Next(6) == 0)
            {
                var target = prior[random.Next(prior.Count)];
                var reprioritized = random.Next(2) == 0 ? "normal" : "urgent";
                engine.Process(++line, Encoding.UTF8.GetBytes($"{{\"type\":\"reprioritize\",\"target\":\"{target}\",\"priority\":\"{reprioritized}\"}}"));
            }
            if (random.Next(8) == 0)
            {
                var target = prior[random.Next(prior.Count)];
                engine.Process(++line, Encoding.UTF8.GetBytes($"{{\"type\":\"cancel\",\"target\":\"{target}\"}}"));
            }
            CheckInvariants(engine);
        }
        engine.Process(++line, Encoding.UTF8.GetBytes(FormattableString.Invariant($"{{\"type\":\"eod\",\"day\":{day}}}")));
        CheckInvariants(engine);
        return engine.Dump();
    }

    private static void CheckInvariants(SettlementEngine engine)
    {
        long total = 0;
        foreach (var currency in engine.Config.Currencies)
        foreach (var account in currency.Accounts)
        {
            var (balance, found) = engine.Balance(currency.Code, account.Participant);
            Assert.True(found);
            Assert.True(balance >= -account.CreditLine);
            total += balance;
        }
        Assert.Equal(500, total);
    }

    private static string AccountPolicyConfig(string globalPolicy, string? accountPolicy)
    {
        var policyField = accountPolicy is null ? "" : $"\"queuePolicy\":{accountPolicy},";
        return "{\"type\":\"config\",\"queuePolicy\":\"" + globalPolicy + "\",\"cycleEvery\":0,\"maxAmount\":1,\"maxPending\":1,\"currencies\":[\"EUR\"],\"participants\":[{\"id\":\"A\",\"active\":true,\"accounts\":[{\"currency\":\"EUR\"," + policyField +
            "\"balance\":0,\"creditLine\":0,\"urgentReserve\":0,\"maxPayment\":0,\"dailyCap\":0}]}]}";
    }

    private static string TestConfig(string policy, int cycleEvery, int openingBalance) =>
        FormattableString.Invariant($"{{\"type\":\"config\",\"queuePolicy\":\"{policy}\",\"cycleEvery\":{cycleEvery},\"maxAmount\":1000000000000,\"maxPending\":1000000,\"currencies\":[\"EUR\"],\"participants\":[{{\"id\":\"A\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":{openingBalance},\"creditLine\":50,\"urgentReserve\":5,\"maxPayment\":0,\"dailyCap\":0}}]}},{{\"id\":\"B\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":100,\"creditLine\":50,\"urgentReserve\":5,\"maxPayment\":0,\"dailyCap\":0}}]}},{{\"id\":\"C\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":100,\"creditLine\":50,\"urgentReserve\":5,\"maxPayment\":0,\"dailyCap\":0}}]}},{{\"id\":\"D\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":100,\"creditLine\":50,\"urgentReserve\":5,\"maxPayment\":0,\"dailyCap\":0}}]}},{{\"id\":\"E\",\"active\":true,\"accounts\":[{{\"currency\":\"EUR\",\"balance\":100,\"creditLine\":50,\"urgentReserve\":5,\"maxPayment\":0,\"dailyCap\":0}}]}}]}}");

    private static string FindRepositoryRoot()
    {
        for (var directory = new DirectoryInfo(AppContext.BaseDirectory); directory is not null; directory = directory.Parent)
            if (Directory.Exists(Path.Combine(directory.FullName, "conformance", "cases"))) return directory.FullName;
        throw new DirectoryNotFoundException("could not locate repository conformance fixtures");
    }

    private static List<byte[]> ReadNonBlankLines(byte[] input)
    {
        var result = new List<byte[]>();
        var start = 0;
        for (var i = 0; i <= input.Length; i++)
        {
            if (i != input.Length && input[i] != '\n') continue;
            var line = input.AsSpan(start, i - start);
            start = i + 1;
            if (line.IsEmpty || IsBlank(line)) continue;
            result.Add(line.ToArray());
        }
        return result;
    }

    private static bool IsBlank(ReadOnlySpan<byte> line)
    {
        foreach (var value in line)
            if (value is not ((byte)' ') and not ((byte)'\t') and not ((byte)'\r')) return false;
        return true;
    }
}
