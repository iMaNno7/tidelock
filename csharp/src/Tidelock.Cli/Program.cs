using System.Collections.Concurrent;
using System.Diagnostics;
using System.Net;
using System.Text.Json;
using System.Text.Json.Serialization;
using Tidelock.Core;

namespace Tidelock.Cli;

internal static class Program
{
    private static async Task<int> Main(string[] args)
    {
        try
        {
            if (args.Length == 0) throw new ArgumentException("usage: Tidelock.Cli <run|serve> [options]");
            return args[0] switch
            {
                "run" => Run(args[1..]),
                "bench" => Bench(args[1..]),
                "serve" => await Serve(args[1..]).ConfigureAwait(false),
                _ => throw new ArgumentException($"unknown command {args[0]}; expected run or serve")
            };
        }
        catch (Exception error)
        {
            Console.Error.WriteLine($"tidelock: {error.Message}");
            return 1;
        }
    }

    private static int Run(string[] args)
    {
        var digest = args.Contains("--digest", StringComparer.Ordinal);
        var options = Options(args.Where(arg => arg != "--digest").ToArray(), ["--in"]);
        using var input = options.TryGetValue("--in", out var path) ? File.OpenRead(path) : Console.OpenStandardInput();
        var engine = BatchRunner.Run(input, keepDump: !digest);
        if (digest) Console.Out.WriteLine(engine.Digest());
        else Console.OpenStandardOutput().Write(engine.Dump());
        return 0;
    }

    private sealed record Sample(
        [property: JsonPropertyName("elapsed_ns")] long ElapsedNS,
        [property: JsonPropertyName("cpu_ns")] long CPUNS,
        [property: JsonPropertyName("commands")] ulong Commands,
        [property: JsonPropertyName("events")] ulong Events,
        [property: JsonPropertyName("digest")] string Digest,
        [property: JsonPropertyName("allocated_bytes")] long AllocatedBytes,
        [property: JsonPropertyName("heap_live_bytes")] long HeapLiveBytes,
        [property: JsonPropertyName("gross")] ulong Gross,
        [property: JsonPropertyName("netted")] ulong Netted,
        [property: JsonPropertyName("cycles")] ulong Cycles,
        [property: JsonPropertyName("cycle_ns")] long CycleNS);

    private static int Bench(string[] args)
    {
        var options = Options(args, ["--in", "--iterations"]);
        if (!options.TryGetValue("--in", out var path) ||
            !int.TryParse(options.GetValueOrDefault("--iterations", "10"), out var iterations) || iterations < 1)
            throw new ArgumentException("usage: Tidelock.Cli bench --in file [--iterations n]");
        var input = File.ReadAllBytes(path);

        Sample Measure()
        {
            GC.Collect();
            GC.WaitForPendingFinalizers();
            GC.Collect();
            using var process = Process.GetCurrentProcess();
            var allocatedBefore = GC.GetTotalAllocatedBytes(true);
            var cpuBefore = process.TotalProcessorTime.Ticks;
            var started = Stopwatch.GetTimestamp();
            using var stream = new MemoryStream(input, writable: false);
            var engine = BatchRunner.Run(stream, keepDump: false);
            var elapsed = Stopwatch.GetElapsedTime(started).Ticks * 100;
            var cpu = process.TotalProcessorTime.Ticks - cpuBefore;
            var allocated = GC.GetTotalAllocatedBytes(true) - allocatedBefore;
            var heap = GC.GetTotalMemory(false);
            var stats = engine.Stats();
            return new Sample(elapsed, cpu * 100, engine.CommandsProcessed(), engine.Lines(), engine.Digest(), allocated, heap,
                stats.Gross, stats.Netted, stats.Cycles, stats.CycleNanos);
        }

        _ = Measure();
        var samples = Enumerable.Range(0, iterations).Select(_ => Measure()).ToArray();
        Console.WriteLine(JsonSerializer.Serialize(new
        {
            implementation = "dotnet",
            runtime_version = Environment.Version.ToString(),
            workers = 1,
            warmup_runs = 1,
            samples
        }));
        return 0;
    }

    private static async Task<int> Serve(string[] args)
    {
        var options = Options(args, ["--journal", "--config", "--addr"]);
        if (!options.TryGetValue("--journal", out var journalPath))
            throw new ArgumentException("usage: Tidelock.Cli serve --journal path [--config file] [--addr host:port]");
        byte[]? configLine = null;
        if (options.TryGetValue("--config", out var configPath))
        {
            configLine = File.ReadAllBytes(configPath);
            if (configLine.Length > 0 && configLine[^1] == '\n') configLine = configLine[..^1];
            if (configLine.Contains((byte)'\n')) throw new FormatException("configuration file must contain one JSON line");
        }
        var address = options.GetValueOrDefault("--addr", "127.0.0.1:8080");
        var prefix = address.StartsWith("http://", StringComparison.OrdinalIgnoreCase)
            ? address.TrimEnd('/') + "/"
            : $"http://{address.TrimEnd('/')}/";
        using var listener = new HttpListener();
        listener.Prefixes.Add(prefix);
        using var stop = new CancellationTokenSource();
        var app = HttpApp.Open(journalPath, configLine, () =>
        {
            try { listener.Stop(); } catch (HttpListenerException) { }
        });
        var handlers = new ConcurrentDictionary<Task, byte>();
        Exception? handlerFailure = null;
        Console.CancelKeyPress += (_, eventArgs) =>
        {
            eventArgs.Cancel = true;
            stop.Cancel();
            try { listener.Stop(); } catch (HttpListenerException) { }
        };
        listener.Start();
        Console.Error.WriteLine($"Tidelock listening on {prefix}");
        try
        {
            while (!stop.IsCancellationRequested && !app.IsFailed)
            {
                HttpListenerContext context;
                try { context = await listener.GetContextAsync().ConfigureAwait(false); }
                catch (HttpListenerException) when (stop.IsCancellationRequested || app.IsFailed) { break; }
                catch (ObjectDisposedException) when (stop.IsCancellationRequested || app.IsFailed) { break; }
                var handler = app.HandleAsync(context);
                handlers.TryAdd(handler, 0);
                _ = handler.ContinueWith(completed =>
                {
                    handlers.TryRemove(completed, out _);
                    if (completed.IsFaulted)
                        Interlocked.CompareExchange(ref handlerFailure, completed.Exception?.GetBaseException(), null);
                }, CancellationToken.None, TaskContinuationOptions.ExecuteSynchronously, TaskScheduler.Default);
            }
            await Task.WhenAll(handlers.Keys).ConfigureAwait(false);
            if (handlerFailure is not null) throw handlerFailure;
            return app.IsFailed ? 1 : 0;
        }
        finally { app.Dispose(); }
    }

    private static Dictionary<string, string> Options(string[] args, string[] allowed)
    {
        var result = new Dictionary<string, string>(StringComparer.Ordinal);
        for (var i = 0; i < args.Length; i += 2)
        {
            var name = args[i];
            if (!allowed.Contains(name, StringComparer.Ordinal) || i + 1 >= args.Length ||
                !result.TryAdd(name, args[i + 1]))
                throw new ArgumentException($"invalid or repeated option {name}");
        }
        return result;
    }
}
