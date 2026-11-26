using System.Globalization;
using System.Text.Json;

namespace Tidelock.Core;

public static class Limits
{
    public const int MaxLineBytes = 65_536;
    public const long MaxAmount = 1_000_000_000_000;
    public const long MaxMoney = 1_000_000_000_000_000;
    public const int MaxPending = 1_000_000;
    public const int MaxParticipants = 4096;
}

public enum QueuePolicy : byte { Fifo, Bypass }

public sealed record AccountConfig(string Participant, long Balance, long CreditLine,
    long UrgentReserve, long MaxPayment, long DailyCap, QueuePolicy Policy);

public sealed record CurrencyConfig(string Code, AccountConfig[] Accounts);

internal sealed record ParticipantConfig(bool Active, int[] AccountIndexes);

public sealed class Config
{
    internal Config(QueuePolicy policy, long cycleEvery, long maxAmount, int maxPending,
        CurrencyConfig[] currencies, Dictionary<string, int> currencyIndexes,
        Dictionary<string, ParticipantConfig> participants)
    {
        Policy = policy;
        CycleEvery = cycleEvery;
        MaxAmount = maxAmount;
        MaxPending = maxPending;
        Currencies = currencies;
        CurrencyIndexes = currencyIndexes;
        Participants = participants;
    }

    public QueuePolicy Policy { get; }
    public long CycleEvery { get; }
    public long MaxAmount { get; }
    public int MaxPending { get; }
    public IReadOnlyList<CurrencyConfig> Currencies { get; }
    internal Dictionary<string, int> CurrencyIndexes { get; }
    internal Dictionary<string, ParticipantConfig> Participants { get; }

    public static Config Parse(ReadOnlySpan<byte> line)
    {
        if (line.Length > Limits.MaxLineBytes) throw new FormatException("config line exceeds 65536 bytes");
        if (line.StartsWith(new byte[] { 0xEF, 0xBB, 0xBF })) throw new FormatException("config must not contain a BOM");
        using var document = JsonDocument.Parse(line.ToArray());
        var root = Object(document.RootElement,
            ["type", "queuePolicy", "cycleEvery", "maxAmount", "maxPending", "currencies", "participants"]);
        RequireExact(root, ["type", "queuePolicy", "cycleEvery", "maxAmount", "maxPending", "currencies", "participants"]);
        if (String(root["type"]) != "config") throw new FormatException("first line must have type config");

        var policy = ParseQueuePolicy(String(root["queuePolicy"]));
        var cycleEvery = Integer(root["cycleEvery"]);
        var maxAmount = Integer(root["maxAmount"]);
        var maxPendingValue = Integer(root["maxPending"]);
        if (cycleEvery is < 0 or > 1_000_000_000) throw new FormatException("cycleEvery out of range");
        if (maxAmount is < 1 or > Limits.MaxAmount) throw new FormatException("maxAmount out of range");
        if (maxPendingValue is < 1 or > Limits.MaxPending) throw new FormatException("maxPending out of range");

        var currencyCodes = Array(root["currencies"]).Select(String).ToArray();
        if (currencyCodes.Any(code => !ValidCurrency(code))) throw new FormatException("invalid currency code");
        if (currencyCodes.Distinct(StringComparer.Ordinal).Count() != currencyCodes.Length)
            throw new FormatException("duplicate currency code");
        System.Array.Sort(currencyCodes, StringComparer.Ordinal);
        var currencyIndexes = currencyCodes.Select((code, index) => (code, index))
            .ToDictionary(pair => pair.code, pair => pair.index, StringComparer.Ordinal);
        var accountLists = currencyCodes.Select(_ => new List<AccountConfig>()).ToArray();
        var participants = new Dictionary<string, ParticipantConfig>(StringComparer.Ordinal);
        var rawParticipants = Array(root["participants"]).Select(value =>
        {
            var fields = Object(value, ["id", "active", "accounts"]);
            RequireExact(fields, ["id", "active", "accounts"]);
            var id = String(fields["id"]);
            if (!ValidId(id)) throw new FormatException($"invalid participant id {id}");
            if (fields["active"].ValueKind is not (JsonValueKind.True or JsonValueKind.False))
                throw new FormatException($"invalid active flag for {id}");
            return (Id: id, Active: fields["active"].GetBoolean(), Accounts: Array(fields["accounts"]));
        }).ToArray();
        if (rawParticipants.Length > Limits.MaxParticipants) throw new FormatException("too many participants");
        if (rawParticipants.Select(item => item.Id).Distinct(StringComparer.Ordinal).Count() != rawParticipants.Length)
            throw new FormatException("duplicate participant id");

        foreach (var participant in rawParticipants.OrderBy(item => item.Id, StringComparer.Ordinal))
        {
            var indexes = Enumerable.Repeat(-1, currencyCodes.Length).ToArray();
            participants.Add(participant.Id, new ParticipantConfig(participant.Active, indexes));
            foreach (var accountElement in participant.Accounts)
            {
                var fields = Object(accountElement,
                    ["currency", "queuePolicy", "balance", "creditLine", "urgentReserve", "maxPayment", "dailyCap"]);
                if (new[] { "currency", "balance", "creditLine", "urgentReserve", "maxPayment", "dailyCap" }
                    .Any(name => !fields.ContainsKey(name))) throw new FormatException("missing required account field");
                var code = String(fields["currency"]);
                if (!currencyIndexes.TryGetValue(code, out var currencyIndex) || indexes[currencyIndex] >= 0)
                    throw new FormatException($"bad or repeated account currency for {participant.Id}");
                var balance = Integer(fields["balance"]);
                var creditLine = Integer(fields["creditLine"]);
                var reserve = Integer(fields["urgentReserve"]);
                var maxPayment = Integer(fields["maxPayment"]);
                var dailyCap = Integer(fields["dailyCap"]);
                var accountPolicy = fields.TryGetValue("queuePolicy", out var accountPolicyValue)
                    ? ParseQueuePolicy(String(accountPolicyValue))
                    : policy;
                if (creditLine is < 0 or > Limits.MaxMoney || reserve is < 0 or > Limits.MaxMoney ||
                    maxPayment is < 0 or > Limits.MaxMoney || dailyCap is < 0 or > Limits.MaxMoney)
                    throw new FormatException($"account limit out of range for {participant.Id}");
                if (balance < -creditLine || balance > Limits.MaxMoney)
                    throw new FormatException($"balance out of range for {participant.Id}");
                indexes[currencyIndex] = accountLists[currencyIndex].Count;
                accountLists[currencyIndex].Add(new AccountConfig(participant.Id, balance,
                    creditLine, reserve, maxPayment, dailyCap, accountPolicy));
            }
        }

        var currencies = currencyCodes.Select((code, index) =>
            new CurrencyConfig(code, accountLists[index].ToArray())).ToArray();
        return new Config(policy, cycleEvery, maxAmount, (int)maxPendingValue,
            currencies, currencyIndexes, participants);
    }

    internal static Dictionary<string, JsonElement> Object(JsonElement value, string[] allowed)
    {
        if (value.ValueKind != JsonValueKind.Object) throw new FormatException("expected JSON object");
        var allowedSet = allowed.ToHashSet(StringComparer.Ordinal);
        var fields = new Dictionary<string, JsonElement>(StringComparer.Ordinal);
        foreach (var property in value.EnumerateObject())
        {
            if (!allowedSet.Contains(property.Name)) throw new FormatException($"unknown field {property.Name}");
            if (!fields.TryAdd(property.Name, property.Value)) throw new FormatException($"duplicate field {property.Name}");
        }
        return fields;
    }

    internal static void RequireExact(Dictionary<string, JsonElement> fields, string[] required)
    {
        if (fields.Count != required.Length || required.Any(name => !fields.ContainsKey(name)))
            throw new FormatException("missing required field");
    }

    internal static JsonElement[] Array(JsonElement value)
    {
        if (value.ValueKind != JsonValueKind.Array) throw new FormatException("expected JSON array");
        return value.EnumerateArray().ToArray();
    }

    internal static string String(JsonElement value)
    {
        if (value.ValueKind != JsonValueKind.String) throw new FormatException("expected JSON string");
        return value.GetString() ?? throw new FormatException("null string");
    }

    internal static long Integer(JsonElement value)
    {
        if (value.ValueKind != JsonValueKind.Number) throw new FormatException("expected JSON integer");
        var raw = value.GetRawText();
        if (!IsInteger(raw) || !long.TryParse(raw, NumberStyles.AllowLeadingSign,
                CultureInfo.InvariantCulture, out var parsed))
            throw new FormatException("expected signed 64-bit integer without fraction or exponent");
        return parsed;
    }

    internal static bool ValidId(string value)
    {
        if (value.Length is < 1 or > 64) return false;
        foreach (var c in value)
            if (!(c is >= 'a' and <= 'z' or >= 'A' and <= 'Z' or >= '0' and <= '9' or '.' or '_' or '-')) return false;
        return true;
    }

    internal static bool ValidCurrency(string value) => value.Length == 3 &&
        value.All(c => c is >= 'A' and <= 'Z');

    private static QueuePolicy ParseQueuePolicy(string value) => value switch
    {
        "fifo" => QueuePolicy.Fifo,
        "bypass" => QueuePolicy.Bypass,
        _ => throw new FormatException($"unknown queuePolicy {value}")
    };

    private static bool IsInteger(string value)
    {
        var index = value.StartsWith('-') ? 1 : 0;
        if (index == value.Length) return false;
        if (value[index] == '0') return index + 1 == value.Length;
        if (value[index] is < '1' or > '9') return false;
        for (index++; index < value.Length; index++)
            if (value[index] is < '0' or > '9') return false;
        return true;
    }
}

internal enum CommandKind : byte { Invalid, Pay, Cancel, Reprioritize, EndOfDay }

internal sealed record Payload(long Day, string Currency, string From, string To,
    long Amount, bool Urgent, string After, string AfterAll);

internal sealed class Command
{
    public CommandKind Kind { get; init; }
    public string Id { get; init; } = "";
    public long Day { get; init; }
    public Payload Payload { get; init; } = new(0, "", "", "", 0, false, "", "");
    public string After { get; init; } = "";
    public string[] AfterAll { get; init; } = [];
    public long Amount { get; init; }
    public bool Urgent { get; init; }
    public int Currency { get; init; } = -1;
    public int From { get; init; } = -1;
    public int To { get; init; } = -1;
    public string ReferenceCode { get; init; } = "";
}
