import { test, expect } from '@playwright/test';
import { once } from 'node:events';
import { createServer as createOrigin, request as sendHTTP, type IncomingMessage } from 'node:http';
import { createServer as reservePort, type AddressInfo, type Server } from 'node:net';
import type { Overview } from '../src/types';

async function listenLocally(server: Server) {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return (server.address() as AddressInfo).port;
}

async function closeListener(server: Server) {
  await new Promise<void>((resolve, reject) => {
    server.close((error) => (error ? reject(error) : resolve()));
  });
}

test('真实服务支持配置、流量排行和会话管理', async ({ page, request }) => {
  test.setTimeout(90000);
  const errors: string[] = [];
  page.on('pageerror', (error) => errors.push(error.message));
  const origin = 'http://127.0.0.1:4180';
  await page.goto('/');
  await page.getByLabel('管理员用户名').fill('integration-admin');
  await page.getByLabel('管理员密码', { exact: true }).fill('IntegrationPassword!42');
  await page.getByLabel('确认密码', { exact: true }).fill('IntegrationPassword!42');
  await page.getByRole('button', { name: '初始化并进入控制台' }).click();
  await expect(page.getByRole('heading', { name: '网络总览', exact: true })).toBeVisible();

  const settings = await (await page.request.get('/api/settings')).json();
  const savedSettings = await page.request.put('/api/settings', {
    headers: { Origin: origin },
    data: {
      web_listen: settings.web_listen,
      database_path: settings.database_path,
      log_level: settings.log_level,
      log_retention_days: settings.log_retention_days,
      session_lifetime: settings.session_lifetime,
      vohive: {
        ...settings.vohive,
        enabled: true,
        base_url: 'http://127.0.0.1:9999',
        username: 'test',
        password: 'TestVohivePassword!42',
      },
    },
  });
  expect(savedSettings.ok(), await savedSettings.text()).toBe(true);
  const saved = await savedSettings.json();
  expect(saved.vohive_password_set).toBe(true);
  expect(saved.vohive).not.toHaveProperty('password');
  await page.getByRole('button', { name: '新建出口' }).click();
  await page.getByLabel('出口名称').fill('真实接口测试');
  await page.getByLabel('出口网口', { exact: true }).fill('lo');
  await page.getByLabel('Vohive 设备编码').fill('Y42');
  await page.getByRole('switch', { name: '保存后启用此实例' }).click();
  await page.getByRole('tab', { name: '协议与认证' }).click();
  await page.getByLabel('代理认证方式').click();
  const authMenu = page.locator('.ant-select-dropdown:visible');
  await expect(authMenu).toBeInViewport();
  await expect(authMenu).not.toHaveClass(/ant-slide-up-(enter|appear)/);
  await authMenu.getByText('用户名与密码', { exact: true }).click();
  await page.getByRole('button', { name: '添加认证用户' }).click();
  await page.getByRole('textbox', { name: '代理用户名' }).fill('alice');
  await page.getByRole('textbox', { name: '代理用户密码' }).fill('ProxyPassword!42');
  await page.getByRole('tab', { name: 'UDP 中继' }).click();
  await page.getByLabel('固定 Relay 端口池').fill('12000, 12007, 53000');
  await page.getByRole('button', { name: '保存并应用' }).click();
  await expect(page.getByRole('dialog')).toBeHidden();

  await page.reload();
  await page.getByRole('button', { name: '编辑 真实接口测试' }).click();
  await expect(page.getByLabel('Vohive 设备编码')).toHaveValue('Y42');
  await page.getByLabel('出口名称').fill('真实接口测试已编辑');
  await page.getByRole('tab', { name: '协议与认证' }).click();
  await expect(page.getByRole('textbox', { name: '代理用户密码' })).toHaveValue('');
  await page.getByRole('tab', { name: 'UDP 中继' }).click();
  await expect(page.getByLabel('固定 Relay 端口池')).toHaveValue('12000, 12007, 53000');
  await page.getByRole('button', { name: '保存并应用' }).click();
  await expect(page.getByRole('dialog')).toBeHidden();
  const servers = await (await page.request.get('/api/servers')).json();
  expect(servers[0].vohive_device_id).toBe('Y42');
  expect(servers[0].auth.password_unchanged).toEqual(['alice']);
  expect(servers[0].udp.relay_ports).toEqual([12000, 12007, 53000]);

  await test.step('经 HTTP 代理转发的正文流量出现在来源和网站排行', async () => {
    const upload = 'test upload data';
    const download = 'test download response';
    const target = createOrigin((call, reply) => {
      call.resume();
      call.once('end', () => reply.end(call.method === 'POST' ? download : 'ok'));
    });
    const targetPort = await listenLocally(target);
    let id: number | undefined;
    try {
      const socksReservation = reservePort();
      const httpReservation = reservePort();
      const [socksPort, httpPort] = await Promise.all([
        listenLocally(socksReservation),
        listenLocally(httpReservation),
      ]);
      await Promise.all([closeListener(socksReservation), closeListener(httpReservation)]);

      const config = await page.request.post('/api/servers', {
        headers: { Origin: origin },
        data: {
          name: '流量统计验证出口',
          enabled: true,
          listen: '127.0.0.1:' + socksPort,
          interface: 'lo',
          http_proxy: { enabled: true, listen: '127.0.0.1:' + httpPort },
          dns: { ipv4_only: true },
          heartbeat: { url: 'http://127.0.0.1:' + targetPort, interval: '30s', timeout: '2s' },
        },
      });
      expect(config.ok(), await config.text()).toBe(true);
      id = (await config.json()).id;

      const sent = sendHTTP({
        hostname: '127.0.0.1',
        port: httpPort,
        method: 'POST',
        path: 'http://localhost:' + targetPort + '/traffic',
        headers: { Host: 'localhost:' + targetPort, 'Content-Length': Buffer.byteLength(upload) },
        signal: AbortSignal.timeout(5000),
        agent: false,
      });
      const responseReady = once(sent, 'response') as Promise<[IncomingMessage]>;
      sent.end(upload);
      const [response] = await responseReady;
      let body = '';
      for await (const chunk of response.setEncoding('utf8')) body += chunk;
      expect(response.statusCode).toBe(200);
      expect(body).toBe(download);

      const bytes = { upload_bytes: upload.length, download_bytes: download.length };
      const ranking = async (group: string) => {
        const response = await page.request.get('/api/traffic?group=' + group + '&server_id=' + id);
        expect(response.ok(), await response.text()).toBe(true);
        return response.json();
      };
      await expect
        .poll(async () => (await ranking('source')).rows, { timeout: 25000 })
        .toEqual([{ label: '127.0.0.1', ...bytes }]);
      expect((await ranking('destination')).rows).toEqual([{ label: 'localhost', ...bytes }]);
      const overview: Overview = await (await page.request.get('/api/overview')).json();
      expect(overview.instances.find((instance) => instance.id === id)?.http_metrics).toMatchObject(
        bytes,
      );

      await page.getByRole('menuitem', { name: '流量排行' }).click();
      await expect(page.getByRole('cell', { name: '127.0.0.1', exact: true })).toBeVisible();
      await page.getByRole('tab', { name: '目标网站' }).click();
      await expect(page.getByRole('cell', { name: 'localhost', exact: true })).toBeVisible();
      await expect(
        page.getByLabel('总流量：' + (upload.length + download.length) + ' B'),
      ).toBeVisible();
    } finally {
      await closeListener(target);
      if (id) {
        const removed = await page.request.delete('/api/servers/' + id, {
          headers: { Origin: origin },
        });
        expect(removed.ok(), await removed.text()).toBe(true);
      }
    }
  });

  await page.getByRole('menuitem', { name: '系统设置' }).click();
  await expect(page.getByLabel('Vohive 密码')).toHaveValue('');
  await page.getByLabel('登录会话有效期').fill('48h');
  await page.getByRole('button', { name: '保存系统设置' }).click();
  await expect
    .poll(async () => (await (await page.request.get('/api/settings')).json()).session_lifetime)
    .toBe('48h0m0s');
  const retained = await (await page.request.get('/api/settings')).json();
  expect(retained.vohive_password_set).toBe(true);
  expect(retained.vohive).not.toHaveProperty('password');
  await page.getByRole('switch', { name: '启用 Vohive' }).click();
  await page.getByLabel('清除已保存的 Vohive 密码').check();
  await page.getByRole('button', { name: '保存系统设置' }).click();
  await expect
    .poll(async () => (await (await page.request.get('/api/settings')).json()).vohive_password_set)
    .toBe(false);
  await expect(page.getByText('当前浏览器', { exact: true })).toBeVisible();
  const otherLogin = await request.post('/api/auth/login', {
    headers: { Origin: origin },
    data: { username: 'integration-admin', password: 'IntegrationPassword!42' },
  });
  expect(otherLogin.ok()).toBe(true);
  await page.getByLabel('管理员用户名').fill('updated-admin');
  await page.getByLabel('当前密码', { exact: true }).fill('IntegrationPassword!42');
  await page.getByRole('button', { name: '更新管理员信息' }).click();
  await expect
    .poll(async () => (await (await page.request.get('/api/auth/status')).json()).username)
    .toBe('updated-admin');
  expect((await (await request.get('/api/auth/status')).json()).authenticated).toBe(false);
  await page.getByRole('button', { name: '退出当前', exact: true }).click();
  await page.getByRole('button', { name: /确\s*定/ }).click();
  await expect(page.getByRole('heading', { name: '欢迎回来' })).toBeVisible();
  expect(errors).toEqual([]);
});
