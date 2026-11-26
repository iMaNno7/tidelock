using System.Globalization;
using System.Diagnostics;
using System.Security.Cryptography;
using System.Text;

namespace Tidelock.Core;

public sealed class SettlementEngine
{
    private readonly object _sync = new();
    private readonly CommandParser _parser;
    private readonly CanonicalStream _sequencerStream;
    private readonly Sequencer _sequencer;
    private readonly Partition[] _partitions;
    private ulong _commandsProcessed;

    public SettlementEngine(Config config, bool keepDump = false)
    {
        Config = config;
        _parser = new CommandParser(config);
        _sequencerStream = new CanonicalStream("sequencer", keepDump);
        _sequencer = new Sequencer(config, _sequencerStream);
        _partitions = config.Currencies.Select((currency, index) =>
            new Partition(config, index, currency, keepDump)).ToArray();
    }

    public Config Config { get; }

    public void Process(long line, ReadOnlySpan<byte> data)
    {
        lock (_sync) ProcessCore(line, data);
    }

    public IReadOnlyList<Event> ProcessCapture(long line, ReadOnlySpan<byte> data)
    {
        lock (_sync)
        {
            var events = new List<Event>();
            Capture(events);
            try { ProcessCore(line, data); }
            finally { Capture(null); }
            return events;
        }
    }

    private void ProcessCore(long line, ReadOnlySpan<byte> data)
    {
        _commandsProcessed++;
        var command = _parser.Parse(data);
        var route = _sequencer.Admit(line, command);
        if (route.Currency == Sequencer.NoRoute) return;
        if (route.Currency == Sequencer.AllCurrencies)
        {
            foreach (var partition in _partitions) partition.Apply(route.Operation);
        }
        else _partitions[route.Currency].Apply(route.Operation);
    }

    private void Capture(List<Event>? target)
    {
        _sequencerStream.Capture(target);
        foreach (var partition in _partitions) partition.Output.Capture(target);
    }

    public string Digest()
    {
        lock (_sync)
        {
            var summary = new StringBuilder();
            Add("sequencer", _sequencerStream.Sum());
            foreach (var partition in _partitions) Add(partition.Code, partition.Output.Sum());
            var balances = SHA256.HashData(Encoding.UTF8.GetBytes(Balances()));
            Add("balances", Convert.ToHexString(balances).ToLowerInvariant());
            return Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(summary.ToString())))
                .ToLowerInvariant();

            void Add(string name, string sum) => summary.Append("# ").Append(name).Append('\n').Append(sum).Append('\n');
        }
    }

    public byte[] Dump()
    {
        lock (_sync)
        {
            var dump = new StringBuilder();
            Add("sequencer", _sequencerStream.Dump());
            foreach (var partition in _partitions) Add(partition.Code, partition.Output.Dump());
            Add("balances", Balances());
            return Encoding.UTF8.GetBytes(dump.ToString());

            void Add(string name, string body) => dump.Append("# ").Append(name).Append('\n').Append(body);
        }
    }

    public ulong Lines()
    {
        lock (_sync) return _partitions.Aggregate(_sequencerStream.Lines,
            (sum, partition) => sum + partition.Output.Lines);
    }

    public ulong CommandsProcessed()
    {
        lock (_sync) return _commandsProcessed;
    }

    public SettlementStats Stats()
    {
        lock (_sync)
        {
            ulong gross = 0, netted = 0, cycles = 0, productive = 0, removed = 0;
            long grossValue = 0, nettedValue = 0, cycleNanos = 0;
            var overflow = false;
            foreach (var partition in _partitions)
            {
                var stats = partition.Stats;
                gross += stats.Gross;
                netted += stats.Netted;
                cycles += stats.Cycles;
                productive += stats.Productive;
                removed += stats.Removed;
                cycleNanos += stats.CycleNanos;
                grossValue = AddValue(grossValue, stats.GrossValue, ref overflow);
                nettedValue = AddValue(nettedValue, stats.NettedValue, ref overflow);
                overflow |= stats.ValueOverflow;
            }
            return new SettlementStats(gross, netted, grossValue, nettedValue, cycles, productive, removed, cycleNanos, overflow);
        }
    }

    private static long AddValue(long total, long amount, ref bool overflow)
    {
        if (amount > 0 && total > long.MaxValue - amount)
        {
            overflow = true;
            return long.MaxValue;
        }
        return total + amount;
    }

    public (long Balance, bool Found) Balance(string currency, string participant)
    {
        lock (_sync)
        {
            if (!Config.CurrencyIndexes.TryGetValue(currency, out var currencyIndex) ||
                !Config.Participants.TryGetValue(participant, out var entry)) return (0, false);
            var accountIndex = entry.AccountIndexes[currencyIndex];
            return accountIndex < 0 ? (0, false) : (_partitions[currencyIndex].Accounts[accountIndex].Balance, true);
        }
    }

    public (string Status, string Reason, bool Found) PaymentStatus(string id)
    {
        lock (_sync)
        {
            if (!_sequencer.Seen.TryGetValue(id, out var record)) return ("", "", false);
            if (record.Code.Length > 0) return ("rejected", record.Code, true);
            var payment = _partitions[record.Currency].Routed[id];
            return (payment.StatusText, payment.Reason, true);
        }
    }

    private string Balances()
    {
        var output = new StringBuilder();
        foreach (var partition in _partitions)
        foreach (var account in partition.Accounts)
            output.Append(partition.Code).Append(',').Append(account.Config.Participant).Append(',')
                .Append(account.Balance.ToString(CultureInfo.InvariantCulture)).Append('\n');
        return output.ToString();
    }
}

internal readonly record struct Operation(CommandKind Kind, string Id = "", string After = "",
    int From = -1, int To = -1, long Amount = 0, bool Urgent = false, long Day = 0,
    string[]? AfterAll = null);

internal readonly record struct Route(int Currency, Operation Operation);

internal sealed record SeenRecord(Payload Payload, string Code, int Currency);

internal sealed class Sequencer(Config config, CanonicalStream output)
{
    public const int NoRoute = -1;
    public const int AllCurrencies = -2;
    private long _day = 1;
    private bool _dayExhausted;
    public Dictionary<string, SeenRecord> Seen { get; } = new(StringComparer.Ordinal);

    public Route Admit(long line, Command command)
    {
        switch (command.Kind)
        {
            case CommandKind.Pay: return AdmitPayment(line, command);
            case CommandKind.Cancel:
            case CommandKind.Reprioritize:
                if (!Seen.TryGetValue(command.Id, out var existing) || existing.Code.Length > 0)
                {
                    Emit(line, command.Id, "NOOP");
                    return new Route(NoRoute, default);
                }
                return new Route(existing.Currency,
                    new Operation(command.Kind, command.Id, Urgent: command.Urgent));
            case CommandKind.EndOfDay:
                if (_dayExhausted || command.Day != _day)
                {
                    Emit(line, "-", "BAD_EOD");
                    return new Route(NoRoute, default);
                }
                if (_day == long.MaxValue) _dayExhausted = true;
                else _day++;
                return new Route(AllCurrencies, new Operation(CommandKind.EndOfDay, Day: command.Day));
            default:
                Emit(line, "-", "SCHEMA");
                return new Route(NoRoute, default);
        }
    }

    private Route AdmitPayment(long line, Command command)
    {
        if (command.ReferenceCode.Length > 0)
        {
            Emit(line, command.Id, command.ReferenceCode);
            return new Route(NoRoute, default);
        }
        if (Seen.TryGetValue(command.Id, out var prior))
        {
            Emit(line, command.Id, prior.Payload == command.Payload ? "DUPLICATE" : "ID_CONFLICT");
            return new Route(NoRoute, default);
        }
        var code = BusinessRules(command.Payload);
        Seen.Add(command.Id, new SeenRecord(command.Payload, code, command.Currency));
        if (code.Length > 0)
        {
            Emit(line, command.Id, code);
            return new Route(NoRoute, default);
        }
        return new Route(command.Currency, new Operation(CommandKind.Pay, command.Id,
            command.After, command.From, command.To, command.Amount, command.Urgent,
            AfterAll: command.AfterAll));
    }

    private string BusinessRules(Payload payload)
    {
        if (_dayExhausted || payload.Day < _day) return "CUTOFF_PASSED";
        if (payload.Day > _day) return "FUTURE_DAY";
        if (payload.Amount <= 0) return "INVALID_AMOUNT";
        if (payload.Amount > config.MaxAmount) return "AMOUNT_TOO_LARGE";
        if (payload.From == payload.To) return "SELF_PAYMENT";
        return "";
    }

    private void Emit(long line, string id, string code) =>
        output.Emit(string.Create(CultureInfo.InvariantCulture, $"{line},{id},{code}"));
}

public sealed record SettlementStats(ulong Gross, ulong Netted, long GrossValue,
    long NettedValue, ulong Cycles, ulong Productive, ulong Removed, long CycleNanos, bool ValueOverflow);

internal readonly record struct PartitionStats(ulong Gross, ulong Netted, long GrossValue,
    long NettedValue, ulong Cycles, ulong Productive, ulong Removed, long CycleNanos, bool ValueOverflow);

internal sealed class Partition
{
    private const ulong NormalBit = 1UL << 62;
    private readonly Config _config;
    private readonly long _cycleEvery;
    private ulong _sequence;
    private long _sinceCycle;
    private int _pendingCount;
    private readonly List<int> _dirty = [];
    private int _dirtyHead;
    private Payment? _pendingHead;
    private Payment? _pendingTail;
    private readonly CycleState _cycle;
    private ulong _gross;
    private ulong _netted;
    private long _grossValue;
    private long _nettedValue;
    private ulong _cycles;
    private ulong _productive;
    private ulong _removed;
    private long _cycleNanos;
    private bool _valueOverflow;

    public Partition(Config config, int index, CurrencyConfig currency, bool keepDump)
    {
        _config = config;
        _cycleEvery = config.CycleEvery;
        Code = currency.Code;
        Output = new CanonicalStream(Code, keepDump);
        Accounts = currency.Accounts.Select(account => new LedgerAccount(account)).ToArray();
        Routed = new Dictionary<string, Payment>(StringComparer.Ordinal);
        _cycle = new CycleState(Accounts.Length);
    }

    public string Code { get; }
    public CanonicalStream Output { get; }
    public LedgerAccount[] Accounts { get; }
    public Dictionary<string, Payment> Routed { get; }
    public PartitionStats Stats => new(_gross, _netted, _grossValue, _nettedValue,
        _cycles, _productive, _removed, _cycleNanos, _valueOverflow);

    public void Apply(Operation operation)
    {
        switch (operation.Kind)
        {
            case CommandKind.Pay: Submit(operation); break;
            case CommandKind.Cancel: Cancel(operation.Id); break;
            case CommandKind.Reprioritize: Reprioritize(operation.Id, operation.Urgent); break;
            case CommandKind.EndOfDay: EndOfDay(operation.Day); break;
        }
    }

    private void Submit(Operation operation)
    {
        var from = Accounts[operation.From];
        var predecessors = operation.AfterAll is { Length: > 0 }
            ? new Payment?[operation.AfterAll.Length]
            : operation.After.Length > 0 ? new Payment?[1] : System.Array.Empty<Payment?>();
        if (operation.After.Length > 0) Routed.TryGetValue(operation.After, out predecessors[0]);
        else if (operation.AfterAll is { Length: > 0 })
            for (var i = 0; i < operation.AfterAll.Length; i++)
                Routed.TryGetValue(operation.AfterAll[i], out predecessors[i]);
        var payment = new Payment
        {
            Id = operation.Id,
            Sequence = ++_sequence,
            Amount = operation.Amount,
            From = operation.From,
            To = operation.To,
            Urgent = operation.Urgent
        };
        Routed.Add(payment.Id, payment);
        var reject = Admission(operation, from, predecessors);
        if (reject.Length > 0)
        {
            RejectAndEmit(payment, reject);
            return;
        }
        if (from.Config.DailyCap > 0) from.SentToday += payment.Amount;
        Track(payment);
        foreach (var predecessor in predecessors)
        {
            if (predecessor is not { IsPending: true }) continue;
            payment.RemainingPrerequisites++;
            predecessor.Waiting.Add(payment);
        }
        if (payment.RemainingPrerequisites > 0)
        {
            payment.Status = PaymentStatus.Held;
            Output.Emit($"hold,{payment.Id}");
        }
        else
        {
            from.Queue.Insert(payment);
            var eligible = from.Config.Policy == QueuePolicy.Bypass || ReferenceEquals(from.Queue.First, payment);
            if (eligible && payment.Amount <= from.Available(payment.Urgent))
            {
                SettleGross(payment);
                Drain();
            }
            else Output.Emit($"queue,{payment.Id}");
        }
        if (_cycleEvery > 0 && ++_sinceCycle == _cycleEvery)
        {
            _sinceCycle = 0;
            RunCycle();
        }
    }

    private string Admission(Operation operation, LedgerAccount from, Payment?[] predecessors)
    {
        if (_pendingCount >= _config.MaxPending) return "PARTITION_FULL";
        if (from.Config.MaxPayment > 0 && operation.Amount > from.Config.MaxPayment) return "LIMIT_PAYMENT";
        if (from.Config.DailyCap > 0 && operation.Amount > from.Config.DailyCap - from.SentToday) return "LIMIT_DAILY";
        if (predecessors.Any(predecessor => predecessor is null)) return "UNKNOWN_DEPENDENCY";
        if (predecessors.Any(predecessor => predecessor!.Status is PaymentStatus.Rejected or PaymentStatus.Cancelled))
            return "DEPENDENCY_FAILED";
        return "";
    }

    private void Track(Payment payment)
    {
        var from = Accounts[payment.From];
        var to = Accounts[payment.To];
        from.Pending.Insert(payment);
        from.PendingOut += payment.Amount;
        to.PendingIn += payment.Amount;
        if (!payment.Urgent) from.PendingNormal++;
        payment.PendingPrevious = _pendingTail;
        if (_pendingTail is null) _pendingHead = payment;
        else _pendingTail.PendingNext = payment;
        _pendingTail = payment;
        _pendingCount++;
    }

    private void Retire(Payment payment, PaymentStatus status)
    {
        var from = Accounts[payment.From];
        var to = Accounts[payment.To];
        if (payment.Status == PaymentStatus.Queued) from.Queue.Remove(payment.Key);
        from.Pending.Remove(payment.Key);
        from.PendingOut -= payment.Amount;
        to.PendingIn -= payment.Amount;
        if (!payment.Urgent) from.PendingNormal--;
        if (payment.PendingPrevious is null) _pendingHead = payment.PendingNext;
        else payment.PendingPrevious.PendingNext = payment.PendingNext;
        if (payment.PendingNext is null) _pendingTail = payment.PendingPrevious;
        else payment.PendingNext.PendingPrevious = payment.PendingPrevious;
        payment.PendingPrevious = null;
        payment.PendingNext = null;
        _pendingCount--;
        payment.Status = status;
    }

    private static void Reject(Payment payment, string code)
    {
        payment.Status = PaymentStatus.Rejected;
        payment.Reason = code;
    }

    private void RejectAndEmit(Payment payment, string code)
    {
        Reject(payment, code);
        Output.Emit($"reject,{payment.Id},{code}");
    }

    private void MarkDirty(int account)
    {
        if (Accounts[account].Dirty) return;
        Accounts[account].Dirty = true;
        _dirty.Add(account);
    }

    private void Release(Payment settled)
    {
        foreach (var dependent in settled.Waiting)
        {
            if (dependent.Status != PaymentStatus.Held) continue;
            dependent.RemainingPrerequisites--;
            if (dependent.RemainingPrerequisites > 0) continue;
            dependent.Status = PaymentStatus.Queued;
            Accounts[dependent.From].Queue.Insert(dependent);
            Output.Emit($"release,{dependent.Id}");
            MarkDirty(dependent.From);
        }
        settled.Waiting.Clear();
    }

    private void SettleGross(Payment payment)
    {
        Retire(payment, PaymentStatus.Settled);
        Accounts[payment.From].Balance -= payment.Amount;
        Accounts[payment.To].Balance += payment.Amount;
        _gross++;
        AddValue(ref _grossValue, payment.Amount);
        Output.Emit($"settle,{payment.Id},gross");
        MarkDirty(payment.To);
        Release(payment);
    }

    private void Drain()
    {
        while (_dirtyHead < _dirty.Count)
        {
            var accountIndex = _dirty[_dirtyHead++];
            var account = Accounts[accountIndex];
            account.Dirty = false;
            if (account.Config.Policy == QueuePolicy.Fifo)
            {
                while (account.Queue.First is { } head && head.Amount <= account.Available(head.Urgent))
                    SettleGross(head);
            }
            else DrainBypass(account);
            if (_dirtyHead > 64 && _dirtyHead * 2 > _dirty.Count)
            {
                _dirty.RemoveRange(0, _dirtyHead);
                _dirtyHead = 0;
            }
        }
        _dirty.Clear();
        _dirtyHead = 0;
    }

    private void DrainBypass(LedgerAccount account)
    {
        ulong cursor = 0;
        while (true)
        {
            Payment? payment = null;
            if (cursor < NormalBit)
            {
                var urgent = account.Queue.FirstFit(cursor, account.Available(true));
                if (urgent?.Urgent == true) payment = urgent;
            }
            if (payment is null) payment = account.Queue.FirstFit(Math.Max(cursor, NormalBit - 1), account.Available(false));
            if (payment is null) return;
            cursor = payment.Key;
            SettleGross(payment);
        }
    }

    private void Cancel(string id)
    {
        if (!Routed.TryGetValue(id, out var payment) || !payment.IsPending)
        {
            Output.Emit($"noop,{id}");
            return;
        }
        Retire(payment, PaymentStatus.Cancelled);
        Output.Emit($"cancel,{id}");
        FailDependents(payment);
        MarkDirty(payment.From);
        Drain();
    }

    private void Reprioritize(string id, bool urgent)
    {
        if (!Routed.TryGetValue(id, out var payment) || !payment.IsPending || payment.Urgent == urgent)
        {
            Output.Emit($"noop,{id}");
            return;
        }
        var from = Accounts[payment.From];
        if (payment.Status == PaymentStatus.Queued) from.Queue.Remove(payment.Key);
        from.Pending.Remove(payment.Key);
        if (!payment.Urgent) from.PendingNormal--;
        payment.Urgent = urgent;
        if (!payment.Urgent) from.PendingNormal++;
        from.Pending.Insert(payment);
        if (payment.Status == PaymentStatus.Queued) from.Queue.Insert(payment);
        Output.Emit($"reprioritize,{id},{(urgent ? "urgent" : "normal")}");
        if (payment.Status == PaymentStatus.Queued)
        {
            MarkDirty(payment.From);
            Drain();
        }
    }

    private void FailDependents(Payment root)
    {
        var failed = new List<Payment>();
        var stack = new Stack<Payment>();
        stack.Push(root);
        while (stack.TryPop(out var current))
        {
            foreach (var dependent in current.Waiting)
            {
                if (dependent.Status != PaymentStatus.Held) continue;
                dependent.Status = PaymentStatus.Rejected;
                failed.Add(dependent);
                stack.Push(dependent);
            }
            current.Waiting.Clear();
        }
        failed.Sort(static (left, right) => left.Sequence.CompareTo(right.Sequence));
        foreach (var dependent in failed)
        {
            Retire(dependent, PaymentStatus.Rejected);
            dependent.Reason = "DEPENDENCY_FAILED";
            Output.Emit($"reject,{dependent.Id},DEPENDENCY_FAILED");
        }
    }

    private void EndOfDay(long day)
    {
        RunCycle();
        var pending = new List<Payment>(_pendingCount);
        for (var payment = _pendingHead; payment is not null; payment = payment.PendingNext) pending.Add(payment);
        foreach (var account in Accounts) account.SentToday = 0;
        foreach (var payment in pending)
        {
            payment.Waiting.Clear();
            Retire(payment, PaymentStatus.Rejected);
            payment.Reason = "EOD_UNSETTLED";
            Output.Emit($"reject,{payment.Id},EOD_UNSETTLED");
        }
        _sinceCycle = 0;
        Output.Emit($"eod,{day.ToString(CultureInfo.InvariantCulture)}");
    }

    private bool Feasible(int index)
    {
        var account = Accounts[index];
        var required = account.Floor;
        if (_cycle.Normal[index] > 0 && _cycle.Net[index] < account.Balance)
            required += account.Config.UrgentReserve;
        return _cycle.Net[index] >= required;
    }

    private void SelectOffsetting()
    {
        _cycle.Heap.Clear();
        for (var i = 0; i < Accounts.Length; i++)
        {
            var account = Accounts[i];
            _cycle.Net[i] = account.Balance + account.PendingIn - account.PendingOut;
            _cycle.Normal[i] = account.PendingNormal;
            _cycle.Cursor[i] = ulong.MaxValue;
            if (!Feasible(i)) _cycle.Heap.Push(i);
        }
        while (_cycle.Heap.Count > 0)
        {
            var index = _cycle.Heap.Pop();
            if (Feasible(index)) continue;
            Payment tail;
            do
            {
                tail = Accounts[index].Pending.Below(_cycle.Cursor[index])
                    ?? throw new InvalidOperationException("infeasible account has no selected outgoing payment");
                _cycle.Cursor[index] = tail.Key;
            } while (tail.RemovedCycle == _cycle.Number);
            Exclude(tail);
            if (!Feasible(index)) _cycle.Heap.Push(index);
        }
    }

    private void Exclude(Payment root)
    {
        _cycle.Stack.Clear();
        _cycle.Stack.Push(root);
        while (_cycle.Stack.TryPop(out var payment))
        {
            if (payment.RemovedCycle == _cycle.Number) continue;
            payment.RemovedCycle = _cycle.Number;
            _removed++;
            _cycle.Net[payment.From] += payment.Amount;
            _cycle.Net[payment.To] -= payment.Amount;
            if (!payment.Urgent) _cycle.Normal[payment.From]--;
            if (!Feasible(payment.To)) _cycle.Heap.Push(payment.To);
            foreach (var dependent in payment.Waiting)
                if (dependent.Status == PaymentStatus.Held) _cycle.Stack.Push(dependent);
        }
    }

    private void RunCycle()
    {
        var started = Stopwatch.GetTimestamp();
        try { RunCycleCore(); }
        finally { _cycleNanos += Stopwatch.GetElapsedTime(started).Ticks * 100; }
    }

    private void RunCycleCore()
    {
        _cycle.Number++;
        _cycles++;
        if (_pendingCount == 0) return;
        SelectOffsetting();
        _cycle.Chosen.Clear();
        for (var payment = _pendingHead; payment is not null; payment = payment.PendingNext)
            if (payment.RemovedCycle != _cycle.Number) _cycle.Chosen.Add(payment);
        if (_cycle.Chosen.Count == 0) return;

        long total = 0;
        foreach (var payment in _cycle.Chosen) total += payment.Amount;
        _productive++;
        _netted += (ulong)_cycle.Chosen.Count;
        AddValue(ref _nettedValue, total);
        Output.Emit(string.Create(CultureInfo.InvariantCulture,
            $"cycle,{_cycle.Number},{_cycle.Chosen.Count},{total}"));
        _cycle.Heap.Clear();
        foreach (var payment in _cycle.Chosen)
        {
            Retire(payment, PaymentStatus.Settled);
            Output.Emit(string.Create(CultureInfo.InvariantCulture, $"settle,{payment.Id},cycle,{_cycle.Number}"));
            Accounts[payment.From].Balance -= payment.Amount;
            Accounts[payment.To].Balance += payment.Amount;
            _cycle.Heap.Push(payment.From);
            _cycle.Heap.Push(payment.To);
        }
        while (_cycle.Heap.Count > 0) MarkDirty(_cycle.Heap.Pop());
        foreach (var payment in _cycle.Chosen) Release(payment);
        Drain();
    }

    private void AddValue(ref long total, long amount)
    {
        if (amount > 0 && total > long.MaxValue - amount)
        {
            total = long.MaxValue;
            _valueOverflow = true;
        }
        else total += amount;
    }

    private sealed class CycleState(int accounts)
    {
        public ulong Number;
        public long[] Net { get; } = new long[accounts];
        public int[] Normal { get; } = new int[accounts];
        public ulong[] Cursor { get; } = new ulong[accounts];
        public MinIndexHeap Heap { get; } = new(accounts);
        public Stack<Payment> Stack { get; } = new();
        public List<Payment> Chosen { get; } = [];
    }

    private sealed class MinIndexHeap(int size)
    {
        private readonly List<int> _items = [];
        private readonly bool[] _member = new bool[size];
        public int Count => _items.Count;
        public void Clear()
        {
            foreach (var item in _items) _member[item] = false;
            _items.Clear();
        }
        public void Push(int value)
        {
            if (_member[value]) return;
            _member[value] = true;
            _items.Add(value);
            var index = _items.Count - 1;
            while (index > 0)
            {
                var parent = (index - 1) / 2;
                if (_items[parent] <= _items[index]) break;
                (_items[parent], _items[index]) = (_items[index], _items[parent]);
                index = parent;
            }
        }
        public int Pop()
        {
            var top = _items[0];
            var last = _items.Count - 1;
            _items[0] = _items[last];
            _items.RemoveAt(last);
            for (var index = 0; ;)
            {
                var child = index * 2 + 1;
                if (child >= _items.Count) break;
                if (child + 1 < _items.Count && _items[child + 1] < _items[child]) child++;
                if (_items[index] <= _items[child]) break;
                (_items[index], _items[child]) = (_items[child], _items[index]);
                index = child;
            }
            _member[top] = false;
            return top;
        }
    }
}
