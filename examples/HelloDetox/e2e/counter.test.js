const {by, device, element, expect} = require('detox');

describe('HelloDetox', () => {
  it('shows Tapped 3 times after three taps', async () => {
    await device.launchApp({newInstance: true});
    const status = element(by.id('status'));
    await expect(status).toHaveText('Tapped 0 times');

    const tap = element(by.id('tap'));
    for (let i = 0; i < 3; i += 1) {
      await tap.tap();
    }

    await expect(status).toHaveText('Tapped 3 times');
  });
});
