using System.Reflection;
using System.Text.Json;
using System.Text.RegularExpressions;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.Configuration;
using Parser.Endpoints;
using Parser.Logging;

// Invoke the pinned handlers in-process. Keep logs disabled because
// Profilarr logs release titles and patterns.
var configuration = new ConfigurationBuilder().AddInMemoryCollection(new Dictionary<string, string?>
{
    ["ParserLogging:ConsoleLogging"] = "false",
    ["ParserLogging:FileLogging"] = "false"
}).Build();
LogSettings.Initialize(configuration);
Log.Initialize(settings: LogSettings.Instance);

var json = new JsonSerializerOptions(JsonSerializerDefaults.Web);
var endpoints = new Dictionary<string, MethodInfo>
{
    ["/parse"] = Handler(typeof(ParseEndpoints), "Handle"),
    ["/match/batch"] = Handler(typeof(MatchEndpoints), "HandleBatchMatch"),
    ["/validate/regex"] = Handler(typeof(ValidateEndpoints), "HandleValidateRegex")
};

// The batch handler catches these exceptions and reports false. Observe
// them before the catch, including on the handler's parallel workers.
int regexTimeouts = 0;
int regexParseFailures = 0;
AppDomain.CurrentDomain.FirstChanceException += (_, args) =>
{
    if (args.Exception is RegexMatchTimeoutException)
        Interlocked.Increment(ref regexTimeouts);
    else if (args.Exception is RegexParseException)
        Interlocked.Increment(ref regexParseFailures);
};

const int maxAttempts = 3;
while (Console.ReadLine() is { } line)
{
    int status = 500;
    object? value = null;
    string? failure = null;
    try
    {
        using var request = JsonDocument.Parse(line);
        var path = request.RootElement.GetProperty("path").GetString()!;
        var handler = endpoints[path];
        var payload = request.RootElement.GetProperty("body");
        var bodyType = handler.GetParameters()[0].ParameterType;
        for (int attempt = 1; attempt <= maxAttempts; attempt++)
        {
            var body = payload.Deserialize(bodyType, json);
            int timeoutsBefore = Volatile.Read(ref regexTimeouts);
            int parseFailuresBefore = Volatile.Read(ref regexParseFailures);
            object? result;
            try
            {
                result = handler.Invoke(null, [body]);
            }
            catch (TargetInvocationException e) when (e.InnerException is RegexMatchTimeoutException)
            {
                result = null;
            }

            // A parse failure takes precedence, even in a timed-out attempt.
            if (parseFailuresBefore != Volatile.Read(ref regexParseFailures))
                break;
            if (timeoutsBefore != Volatile.Read(ref regexTimeouts))
            {
                if (attempt == maxAttempts)
                    failure = "regex timeout";
                continue;
            }
            if (result is IStatusCodeHttpResult response)
            {
                status = response.StatusCode ?? 200;
                value = (result as IValueHttpResult)?.Value;
            }
            break;
        }
    }
    catch (Exception)
    {
        // Fail the request without returning exception text or its inputs.
    }
    Console.WriteLine(JsonSerializer.Serialize(new { status, value, failure }, json));
}

static MethodInfo Handler(Type endpoint, string name) =>
    endpoint.GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic)
    ?? throw new MissingMethodException(endpoint.Name, name);
