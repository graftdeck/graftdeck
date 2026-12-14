const rawUrl = (process.env.GRAFTDECK_URL || '').trim();
const token = (process.env.GRAFTDECK_TOKEN || '').trim();
if (!rawUrl || !token) {
  throw new Error('Set GRAFTDECK_URL and GRAFTDECK_TOKEN before running WebdriverIO.');
}

const platform = (process.env.PLATFORM || 'ios').toLowerCase();
if (platform !== 'ios' && platform !== 'android') {
  throw new Error(`PLATFORM must be "ios" or "android", got "${platform}".`);
}

const parsed = new URL(rawUrl);
const basePath = parsed.pathname.replace(/\/+$/, '');
const wdPath = basePath.endsWith('/wd/hub') ? basePath : `${basePath}/wd/hub`;

const appSource = {};
if (process.env.GRAFTDECK_SESSION) {
  appSource['graftdeck:session'] = process.env.GRAFTDECK_SESSION;
} else if (process.env.GRAFTDECK_APP) {
  appSource['appium:app'] = process.env.GRAFTDECK_APP;
} else {
  appSource['graftdeck:project'] = process.env.GRAFTDECK_PROJECT || `HelloAgent/${platform}`;
}

const deviceCaps = {};
if (process.env.GRAFTDECK_DEVICE) {
  deviceCaps['appium:deviceName'] = process.env.GRAFTDECK_DEVICE;
}
if (process.env.GRAFTDECK_PLATFORM_VERSION) {
  deviceCaps['appium:platformVersion'] = process.env.GRAFTDECK_PLATFORM_VERSION;
}

const platformCaps =
  platform === 'ios'
    ? {
        platformName: 'iOS',
        'appium:automationName': 'XCUITest',
        'appium:bundleId': 'dev.graftdeck.helloagent',
      }
    : {
        platformName: 'Android',
        'appium:automationName': 'UiAutomator2',
        'appium:appPackage': 'dev.graftdeck.helloagent',
        'appium:appActivity': '.MainActivity',
      };

export const config = {
  protocol: parsed.protocol.replace(':', ''),
  hostname: parsed.hostname,
  port: parsed.port ? Number(parsed.port) : parsed.protocol === 'https:' ? 443 : 80,
  path: wdPath,
  // A bearer header on every request: WebdriverIO sends user/key only when it opens the session.
  headers: { Authorization: `Bearer ${token}` },
  specs: ['./test/hello.spec.js'],
  maxInstances: 1,
  logLevel: 'warn',
  waitforTimeout: 15000,
  connectionRetryTimeout: 300000,
  connectionRetryCount: 1,
  capabilities: [
    {
      ...platformCaps,
      ...deviceCaps,
      ...appSource,
      'appium:newCommandTimeout': 300,
    },
  ],
  framework: 'mocha',
  reporters: ['spec'],
  mochaOpts: {
    ui: 'bdd',
    timeout: 300000,
  },
};
