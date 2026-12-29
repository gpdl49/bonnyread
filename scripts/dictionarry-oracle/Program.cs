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

// The batch handler catches timeout and compile exceptions and reports
// false. Observe the original exception before the handler catches it.
int regexFailures = 0;
AppDomain.CurrentDomain.FirstChanceException += (_, args) =>
{
    if (args.Exception is RegexMatchTimeoutException or RegexParseException)
        Interlocked.Increment(ref regexFailures);
};

while (Console.ReadLine() is { } line)
{
    int status = 500;
    object? value = null;
    try
    {
        using var request = JsonDocument.Parse(line);
        var path = request.RootElement.GetProperty("path").GetString()!;
        var handler = endpoints[path];
        var body = request.RootElement.GetProperty("body").Deserialize(handler.GetParameters()[0].ParameterType, json);
        int before = Volatile.Read(ref regexFailures);
        var result = handler.Invoke(null, [body]);
        if (before == Volatile.Read(ref regexFailures) && result is IStatusCodeHttpResult response)
        {
            status = response.StatusCode ?? 200;
            value = (result as IValueHttpResult)?.Value;
        }
    }
    catch (Exception)
    {
        // Fail the request without returning exception text or its inputs.
    }
    Console.WriteLine(JsonSerializer.Serialize(new { status, value }, json));
}

static MethodInfo Handler(Type endpoint, string name) =>
    endpoint.GetMethod(name, BindingFlags.Static | BindingFlags.NonPublic)
    ?? throw new MissingMethodException(endpoint.Name, name);
