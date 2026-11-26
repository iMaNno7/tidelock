using System.Text.Json;

namespace Tidelock.Core;

internal sealed class CommandParser(Config config)
{
    private static readonly string[] Allowed =
        ["type", "id", "day", "currency", "from", "to", "amount", "priority", "after", "afterAll", "target"];

    public Command Parse(ReadOnlySpan<byte> line)
    {
        if (line.Length > Limits.MaxLineBytes || line.StartsWith(new byte[] { 0xEF, 0xBB, 0xBF })) return new Command();
        try
        {
            using var document = JsonDocument.Parse(line.ToArray());
            var fields = Config.Object(document.RootElement, Allowed);
            if (!fields.TryGetValue("type", out var typeElement)) return new Command();
            var type = Config.String(typeElement);
            return type switch
            {
                "pay" => ParsePayment(fields),
                "cancel" => ParseCancel(fields),
                "reprioritize" => ParseReprioritize(fields),
                "eod" => ParseEndOfDay(fields),
                _ => new Command()
            };
        }
        catch (Exception e) when (e is JsonException or FormatException or ArgumentException or InvalidOperationException)
        {
            return new Command();
        }
    }

    private Command ParsePayment(Dictionary<string, JsonElement> f)
    {
        if (f.Count is < 8 or > 9 ||
            !Has(f, "type", "id", "day", "currency", "from", "to", "amount", "priority") ||
            f.Keys.Any(key => key is not ("type" or "id" or "day" or "currency" or "from" or "to" or "amount" or "priority" or "after" or "afterAll")) ||
            f.ContainsKey("after") && f.ContainsKey("afterAll"))
            return new Command();
        var id = Config.String(f["id"]);
        var day = Config.Integer(f["day"]);
        var currency = Config.String(f["currency"]);
        var from = Config.String(f["from"]);
        var to = Config.String(f["to"]);
        var amount = Config.Integer(f["amount"]);
        var priority = Config.String(f["priority"]);
        var after = f.TryGetValue("after", out var afterValue) ? Config.String(afterValue) : "";
        var afterAll = f.TryGetValue("afterAll", out var afterAllValue)
            ? Config.Array(afterAllValue).Select(Config.String).ToArray()
            : [];
        if (!Config.ValidId(id) || !Config.ValidId(from) || !Config.ValidId(to) ||
            !Config.ValidCurrency(currency) || (priority != "urgent" && priority != "normal") ||
            (f.ContainsKey("after") && !Config.ValidId(after)) ||
            (f.ContainsKey("afterAll") && (afterAll.Length is < 1 or > 16 ||
                afterAll.Any(value => !Config.ValidId(value)) ||
                afterAll.Distinct(StringComparer.Ordinal).Count() != afterAll.Length)))
            return new Command();

        Array.Sort(afterAll, StringComparer.Ordinal);
        var payload = new Payload(day, currency, from, to, amount, priority == "urgent", after,
            string.Join(',', afterAll));
        var command = new Command
        {
            Kind = CommandKind.Pay,
            Id = id,
            Day = day,
            Payload = payload,
            After = after,
            AfterAll = afterAll,
            Amount = amount,
            Urgent = payload.Urgent
        };
        return Resolve(command, payload);
    }

    private Command ParseCancel(Dictionary<string, JsonElement> f)
    {
        if (f.Count != 2 || !Has(f, "type", "target")) return new Command();
        var id = Config.String(f["target"]);
        return Config.ValidId(id) ? new Command { Kind = CommandKind.Cancel, Id = id } : new Command();
    }

    private static Command ParseReprioritize(Dictionary<string, JsonElement> f)
    {
        if (f.Count != 3 || !Has(f, "type", "target", "priority")) return new Command();
        var id = Config.String(f["target"]);
        var priority = Config.String(f["priority"]);
        return Config.ValidId(id) && priority is "urgent" or "normal"
            ? new Command { Kind = CommandKind.Reprioritize, Id = id, Urgent = priority == "urgent" }
            : new Command();
    }

    private static Command ParseEndOfDay(Dictionary<string, JsonElement> f)
    {
        if (f.Count != 2 || !Has(f, "type", "day")) return new Command();
        return new Command { Kind = CommandKind.EndOfDay, Day = Config.Integer(f["day"]) };
    }

    private Command Resolve(Command command, Payload payload)
    {
        if (!config.CurrencyIndexes.TryGetValue(payload.Currency, out var currency))
            return WithCode("UNKNOWN_CURRENCY");
        var from = Party(payload.From, currency);
        if (from.Code.Length > 0) return WithCode(from.Code);
        var to = Party(payload.To, currency);
        if (to.Code.Length > 0) return WithCode(to.Code);
        return new Command
        {
            Kind = command.Kind,
            Id = command.Id,
            Day = command.Day,
            Payload = command.Payload,
            After = command.After,
            AfterAll = command.AfterAll,
            Amount = command.Amount,
            Urgent = command.Urgent,
            Currency = currency,
            From = from.Index,
            To = to.Index
        };

        Command WithCode(string code) => new()
        {
            Kind = command.Kind,
            Id = command.Id,
            Day = command.Day,
            Payload = command.Payload,
            After = command.After,
            AfterAll = command.AfterAll,
            Amount = command.Amount,
            Urgent = command.Urgent,
            ReferenceCode = code
        };
    }

    private (int Index, string Code) Party(string id, int currency)
    {
        if (!config.Participants.TryGetValue(id, out var participant)) return (-1, "UNKNOWN_PARTICIPANT");
        if (!participant.Active) return (-1, "INACTIVE_PARTICIPANT");
        var account = participant.AccountIndexes[currency];
        return account < 0 ? (-1, "NO_ACCOUNT") : (account, "");
    }

    private static bool Has(Dictionary<string, JsonElement> fields, params string[] names) =>
        names.All(fields.ContainsKey);
}
