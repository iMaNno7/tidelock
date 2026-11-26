namespace Tidelock.Core;

internal enum PaymentStatus : byte { Queued, Held, Settled, Rejected, Cancelled }

internal sealed class Payment
{
    private const ulong NormalBit = 1UL << 62;

    public required string Id { get; init; }
    public required ulong Sequence { get; init; }
    public required long Amount { get; init; }
    public required int From { get; init; }
    public required int To { get; init; }
    public required bool Urgent { get; set; }
    public ulong Key => Urgent ? Sequence : NormalBit | Sequence;
    public PaymentStatus Status { get; set; }
    public string Reason { get; set; } = "";
    public ulong RemovedCycle { get; set; }
    public int RemainingPrerequisites { get; set; }
    public List<Payment> Waiting { get; } = [];
    public Payment? PendingPrevious { get; set; }
    public Payment? PendingNext { get; set; }
    public bool IsPending => Status is PaymentStatus.Queued or PaymentStatus.Held;
    public string StatusText => Status switch
    {
        PaymentStatus.Queued => "queued",
        PaymentStatus.Held => "held",
        PaymentStatus.Settled => "settled",
        PaymentStatus.Rejected => "rejected",
        PaymentStatus.Cancelled => "cancelled",
        _ => throw new InvalidOperationException("unknown payment status")
    };
}

// PaymentIndex is an ordered treap augmented with each subtree's minimum
// amount, allowing bypass to find the next affordable payment in O(log n).
internal sealed class PaymentIndex
{
    private Node? _root;

    public void Insert(Payment payment)
    {
        var (left, right) = Split(_root, payment.Key);
        _root = Merge(Merge(left, new Node(payment)), right);
    }

    public void Remove(ulong key) => _root = Remove(_root, key);

    public Payment? First
    {
        get
        {
            var node = _root;
            if (node is null) return null;
            while (node.Left is not null) node = node.Left;
            return node.Payment;
        }
    }

    public Payment? Below(ulong exclusive)
    {
        Payment? best = null;
        for (var node = _root; node is not null;)
        {
            if (node.Key < exclusive)
            {
                best = node.Payment;
                node = node.Right;
            }
            else node = node.Left;
        }
        return best;
    }

    public Payment? FirstFit(ulong after, long limit) => FirstFit(_root, after, limit);

    public void Each(Action<Payment> visit) => Each(_root, visit);

    private static Payment? FirstFit(Node? node, ulong after, long limit)
    {
        if (node is null || node.MinimumAmount > limit) return null;
        if (node.Key > after)
        {
            var left = FirstFit(node.Left, after, limit);
            if (left is not null) return left;
            if (node.Payment.Amount <= limit) return node.Payment;
        }
        return FirstFit(node.Right, after, limit);
    }

    private static void Each(Node? node, Action<Payment> visit)
    {
        if (node is null) return;
        Each(node.Left, visit);
        visit(node.Payment);
        Each(node.Right, visit);
    }

    private static (Node? Left, Node? Right) Split(Node? node, ulong key)
    {
        if (node is null) return (null, null);
        if (node.Key < key)
        {
            var (left, right) = Split(node.Right, key);
            node.Right = left;
            node.Update();
            return (node, right);
        }
        else
        {
            var (left, right) = Split(node.Left, key);
            node.Left = right;
            node.Update();
            return (left, node);
        }
    }

    private static Node? Merge(Node? left, Node? right)
    {
        if (left is null) return right;
        if (right is null) return left;
        if (left.Priority > right.Priority)
        {
            left.Right = Merge(left.Right, right);
            left.Update();
            return left;
        }
        right.Left = Merge(left, right.Left);
        right.Update();
        return right;
    }

    private static Node? Remove(Node? node, ulong key)
    {
        if (node is null) return null;
        if (key < node.Key) node.Left = Remove(node.Left, key);
        else if (key > node.Key) node.Right = Remove(node.Right, key);
        else return Merge(node.Left, node.Right);
        node.Update();
        return node;
    }

    private sealed class Node(Payment payment)
    {
        public Payment Payment { get; } = payment;
        public ulong Key { get; } = payment.Key;
        public ulong Priority { get; } = HeapPriority(payment.Key);
        public long MinimumAmount { get; private set; } = payment.Amount;
        public Node? Left { get; set; }
        public Node? Right { get; set; }

        public void Update()
        {
            MinimumAmount = Payment.Amount;
            if (Left is not null) MinimumAmount = Math.Min(MinimumAmount, Left.MinimumAmount);
            if (Right is not null) MinimumAmount = Math.Min(MinimumAmount, Right.MinimumAmount);
        }
    }

    private static ulong HeapPriority(ulong key)
    {
        unchecked
        {
            var value = key + 0x9e3779b97f4a7c15UL;
            value = (value ^ (value >> 30)) * 0xbf58476d1ce4e5b9UL;
            value = (value ^ (value >> 27)) * 0x94d049bb133111ebUL;
            return value ^ (value >> 31);
        }
    }
}

internal sealed class LedgerAccount(AccountConfig config)
{
    public AccountConfig Config { get; } = config;
    public long Balance { get; set; } = config.Balance;
    public long SentToday { get; set; }
    public PaymentIndex Queue { get; } = new();
    public PaymentIndex Pending { get; } = new();
    public long PendingOut { get; set; }
    public long PendingIn { get; set; }
    public int PendingNormal { get; set; }
    public bool Dirty { get; set; }
    public long Floor => -Config.CreditLine;
    public long Available(bool urgent) => Balance - Floor - (urgent ? 0 : Config.UrgentReserve);
}
