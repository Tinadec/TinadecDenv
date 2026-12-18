using System.Text.Json;
using TinadecDenv.Protocol.Abstractions;

namespace TinadecDenv.WasmWorker.Core.Stores;

public sealed class BridgeSecretVault : ISecretVault
{
    private readonly IWorkerHostBridge _bridge;

    public BridgeSecretVault(IWorkerHostBridge bridge)
    {
        _bridge = bridge ?? throw new ArgumentNullException(nameof(bridge));
    }

    public async ValueTask<string?> GetSecretAsync(string key, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        var argsJson = JsonSerializer.Serialize(new VaultKeyValueData { Key = key }, WasmWorkerJsonContext.Default.VaultKeyValueData);
        var resJson = await _bridge.IdbCallAsync("secrets.get", argsJson, cancellationToken).ConfigureAwait(false);
        if (string.IsNullOrWhiteSpace(resJson) || resJson == "null")
        {
            return null;
        }

        var resp = JsonSerializer.Deserialize(resJson, WasmWorkerJsonContext.Default.VaultGetResponse);
        return resp is { Found: true } ? resp.Value : null;
    }

    public async ValueTask SetSecretAsync(string key, string value, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        ArgumentNullException.ThrowIfNull(value);
        var argsJson = JsonSerializer.Serialize(new VaultKeyValueData { Key = key, Value = value }, WasmWorkerJsonContext.Default.VaultKeyValueData);
        await _bridge.IdbCallAsync("secrets.set", argsJson, cancellationToken).ConfigureAwait(false);
    }

    public async ValueTask DeleteSecretAsync(string key, CancellationToken cancellationToken = default)
    {
        ArgumentException.ThrowIfNullOrEmpty(key);
        var argsJson = JsonSerializer.Serialize(new VaultKeyValueData { Key = key }, WasmWorkerJsonContext.Default.VaultKeyValueData);
        await _bridge.IdbCallAsync("secrets.delete", argsJson, cancellationToken).ConfigureAwait(false);
    }
}
