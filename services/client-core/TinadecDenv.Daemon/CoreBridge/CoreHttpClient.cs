using System.Text.Json;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Daemon.CoreBridge;

/// <summary>
/// Pure-infrastructure HTTP probe client for local TinadecCore.Api and TinadecTerminal readiness/status checks.
/// Business session dispatch, streaming, and approval gates belong exclusively to the Unified Node Bus.
/// </summary>
internal sealed class CoreHttpClient
{
    private readonly HttpClient _http;
    private string? _hostControlToken;

    public CoreHttpClient(HttpClient httpClient, string? hostControlToken = null)
    {
        _http = httpClient ?? throw new ArgumentNullException(nameof(httpClient));
        _hostControlToken = hostControlToken ?? Environment.GetEnvironmentVariable("TINADEC_HOST_CONTROL_TOKEN");
    }

    public void SetHostControlToken(string? token) => _hostControlToken = token;

    private HttpRequestMessage CreateRequest(HttpMethod method, string url)
    {
        var req = new HttpRequestMessage(method, url);
        if (!string.IsNullOrEmpty(_hostControlToken))
        {
            req.Headers.TryAddWithoutValidation("X-Tinadec-Host-Control", _hostControlToken);
        }

        req.Headers.TryAddWithoutValidation("X-Tinadec-Storage-Id", "user");
        return req;
    }

    public async Task<CoreHealthResponse?> TryGetHealthAsync(string baseUrl, CancellationToken cancellationToken = default)
    {
        if (!TryBuildProbeUri(baseUrl, ApiRoute.CoreHealth, out var uri))
        {
            return null;
        }

        try
        {
            using var resp = await _http.GetAsync(uri, cancellationToken).ConfigureAwait(false);
            if (!resp.IsSuccessStatusCode)
            {
                return null;
            }

            var json = await resp.Content.ReadAsStringAsync(cancellationToken).ConfigureAwait(false);
            return JsonSerializer.Deserialize(json, DenvJsonContext.Default.CoreHealthResponse);
        }
        catch (Exception ex) when (ex is HttpRequestException or TaskCanceledException or JsonException or NotSupportedException or UriFormatException or InvalidOperationException)
        {
            return null;
        }
    }

    public async Task<CoreReadinessReceipt?> TryGetReadinessAsync(string baseUrl, CancellationToken cancellationToken = default)
    {
        if (!TryBuildProbeUri(baseUrl, ApiRoute.CoreReadiness, out var uri))
        {
            return null;
        }

        try
        {
            using var req = CreateRequest(HttpMethod.Get, uri.ToString());
            using var resp = await _http.SendAsync(req, cancellationToken).ConfigureAwait(false);
            if (!resp.IsSuccessStatusCode)
            {
                return null;
            }

            var json = await resp.Content.ReadAsStringAsync(cancellationToken).ConfigureAwait(false);
            return JsonSerializer.Deserialize(json, DenvJsonContext.Default.CoreReadinessReceipt);
        }
        catch (Exception ex) when (ex is HttpRequestException or TaskCanceledException or JsonException or NotSupportedException or UriFormatException or InvalidOperationException)
        {
            return null;
        }
    }

    public async Task<IReadOnlyList<CoreAgentDirectoryItemDto>> GetAgentsAsync(string baseUrl, CancellationToken cancellationToken = default)
    {
        if (!TryBuildProbeUri(baseUrl, ApiRoute.CoreAgents, out var uri))
        {
            return Array.Empty<CoreAgentDirectoryItemDto>();
        }

        using var req = CreateRequest(HttpMethod.Get, uri.ToString());
        using var resp = await _http.SendAsync(req, cancellationToken).ConfigureAwait(false);
        resp.EnsureSuccessStatusCode();
        var json = await resp.Content.ReadAsStringAsync(cancellationToken).ConfigureAwait(false);
        return JsonSerializer.Deserialize(json, DenvJsonContext.Default.IReadOnlyListCoreAgentDirectoryItemDto)
            ?? Array.Empty<CoreAgentDirectoryItemDto>();
    }

    public async Task<bool> TryProbeHealthyAsync(string baseUrl, string path = "/health", CancellationToken cancellationToken = default)
    {
        if (!TryBuildProbeUri(baseUrl, path, out var uri))
        {
            return false;
        }

        try
        {
            using var resp = await _http.GetAsync(uri, cancellationToken).ConfigureAwait(false);
            return resp.IsSuccessStatusCode;
        }
        catch (Exception ex) when (ex is HttpRequestException or TaskCanceledException or NotSupportedException or UriFormatException or InvalidOperationException)
        {
            return false;
        }
    }

    private static bool TryBuildProbeUri(string baseUrl, string path, out Uri uri)
    {
        uri = default!;
        if (string.IsNullOrWhiteSpace(baseUrl) ||
            !Uri.TryCreate(baseUrl.TrimEnd('/') + path, UriKind.Absolute, out var parsed) ||
            parsed.Scheme is not ("http" or "https"))
        {
            return false;
        }

        uri = parsed;
        return true;
    }
}
