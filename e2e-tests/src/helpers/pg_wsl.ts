import crypto from 'node:crypto';
import net from 'node:net';
import { allocateEphemeralPort } from './process.ts';

export interface WslPgCluster {
  distro: string;
  host: string;
  port: number;
  dbName: string;
  dsn: string;
  dataDir: string;
  stopAndCleanup(): Promise<void>;
  execPsql(sql: string, db?: string): Promise<string>;
}

async function runWslCmd(
  distro: string,
  shellScript: string,
): Promise<{ code: number; stdout: string; stderr: string }> {
  const proc = Bun.spawn(['wsl', '-d', distro, '--', 'sh', '-lc', shellScript], {
    stdout: 'pipe',
    stderr: 'pipe',
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  return { code, stdout: stdout.trim(), stderr: stderr.trim() };
}

async function canTcpConnect(host: string, port: number, timeoutMs = 1500): Promise<boolean> {
  return await new Promise<boolean>((resolve) => {
    const socket = net.createConnection({ host, port });
    const timer = setTimeout(() => {
      socket.destroy();
      resolve(false);
    }, timeoutMs);
    socket.once('connect', () => {
      clearTimeout(timer);
      socket.end();
      resolve(true);
    });
    socket.once('error', () => {
      clearTimeout(timer);
      socket.destroy();
      resolve(false);
    });
  });
}

export async function probeWslPostgres(
  distro = 'FedoraLinux-44',
): Promise<{ available: boolean; version?: string; reason?: string }> {
  if (process.platform !== 'win32') {
    return { available: false, reason: 'WSL2 probe is only applicable on Windows hosts' };
  }
  try {
    const res = await runWslCmd(distro, 'command -v postgres >/dev/null && postgres --version');
    if (res.code !== 0 || !res.stdout) {
      return {
        available: false,
        reason: res.stderr || `postgres binary not found in WSL distro ${distro}`,
      };
    }
    return { available: true, version: res.stdout };
  } catch (err) {
    return { available: false, reason: String(err) };
  }
}

export async function startEphemeralWslPgCluster(opts: {
  distro?: string;
  port?: number;
  dbName?: string;
} = {}): Promise<WslPgCluster> {
  const distro = opts.distro ?? 'FedoraLinux-44';
  const dbName = opts.dbName ?? 'tinadec_denv_e2e';
  const port = opts.port ?? (await allocateEphemeralPort());
  const id = crypto.randomBytes(6).toString('hex');
  const dataDir = `/tmp/denv-e2e-pg-${id}`;
  const logFile = `${dataDir}/pg.log`;

  const initCmd = [
    `rm -rf "${dataDir}"`,
    `mkdir -p "${dataDir}"`,
    `chown -R postgres:postgres "${dataDir}"`,
    `runuser -u postgres -- initdb -D "${dataDir}" --username=postgres --auth=trust --encoding=UTF8 >/dev/null`,
    `printf "listen_addresses = '*'\nport = ${port}\nmax_connections = 50\n" >> "${dataDir}/postgresql.conf"`,
    `printf "host all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\nhost all all 172.16.0.0/12 trust\nhost all all 10.0.0.0/8 trust\n" >> "${dataDir}/pg_hba.conf"`,
    `runuser -u postgres -- pg_ctl -D "${dataDir}" -l "${logFile}" -w start >/dev/null`,
    `runuser -u postgres -- createdb -h 127.0.0.1 -p ${port} -U postgres "${dbName}"`,
  ].join(' && ');

  const startRes = await runWslCmd(distro, initCmd);
  if (startRes.code !== 0) {
    await runWslCmd(
      distro,
      `runuser -u postgres -- pg_ctl -D "${dataDir}" -m immediate stop >/dev/null 2>&1 || true; rm -rf "${dataDir}"`,
    );
    throw new Error(
      `Failed to start ephemeral WSL2 PostgreSQL cluster in ${distro}: ${startRes.stderr || startRes.stdout}`,
    );
  }

  let host = '127.0.0.1';
  if (!(await canTcpConnect('127.0.0.1', port))) {
    const ipRes = await runWslCmd(
      distro,
      "ip -4 -o addr show eth0 | awk '{print $4}' | cut -d/ -f1 | head -n1",
    );
    if (ipRes.code === 0 && ipRes.stdout && (await canTcpConnect(ipRes.stdout, port))) {
      host = ipRes.stdout;
    }
  }

  const dsn = `postgres://postgres@${host}:${port}/${dbName}?sslmode=disable`;

  return {
    distro,
    host,
    port,
    dbName,
    dsn,
    dataDir,
    async execPsql(sql: string, db = dbName): Promise<string> {
      const b64 = Buffer.from(sql, 'utf8').toString('base64');
      const res = await runWslCmd(
        distro,
        `printf '%s' '${b64}' | base64 -d | runuser -u postgres -- psql -h 127.0.0.1 -p ${port} -U postgres -d "${db}" -v ON_ERROR_STOP=1 -At`,
      );
      if (res.code !== 0) {
        throw new Error(`psql failed (${res.code}): ${res.stderr || res.stdout}`);
      }
      return res.stdout;
    },
    async stopAndCleanup(): Promise<void> {
      await runWslCmd(
        distro,
        `runuser -u postgres -- pg_ctl -D "${dataDir}" -m immediate stop >/dev/null 2>&1 || true; rm -rf "${dataDir}"`,
      );
    },
  };
}
