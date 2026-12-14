import { $, driver, expect } from '@wdio/globals';

describe('HelloAgent tap counter', () => {
  it('increments to Tapped 3 times after three taps', async () => {
    const tapSelector = driver.isIOS ? '~tap' : 'id=dev.graftdeck.helloagent:id/tap';
    const statusSelector = driver.isIOS ? '~status' : 'id=dev.graftdeck.helloagent:id/status';

    const tapButton = await $(tapSelector);
    await tapButton.waitForDisplayed({ timeout: 15000 });

    for (let i = 0; i < 3; i += 1) {
      await tapButton.click();
    }

    const status = await $(statusSelector);
    await expect(status).toHaveText('Tapped 3 times');
  });
});
