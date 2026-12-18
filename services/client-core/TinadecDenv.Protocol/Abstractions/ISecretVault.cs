namespace TinadecDenv.Protocol.Abstractions;

public interface ISecretVault
{
    ValueTask<string?> GetSecretAsync(string key, CancellationToken cancellationToken = default);
    ValueTask SetSecretAsync(string key, string value, CancellationToken cancellationToken = default);
    ValueTask DeleteSecretAsync(string key, CancellationToken cancellationToken = default);
}
