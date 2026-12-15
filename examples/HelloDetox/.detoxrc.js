const serial = process.env.ANDROID_SERIAL;
if (!serial) {
  throw new Error('Set ANDROID_SERIAL or run bash run.sh ADB_SERIAL.');
}
const serialPattern = serial.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

module.exports = {
  testRunner: {
    args: {
      $0: 'jest',
      config: 'e2e/jest.config.js',
    },
  },
  apps: {
    android: {
      type: 'android.apk',
      binaryPath: 'android/app/build/outputs/apk/release/app-release.apk',
      testBinaryPath: 'android/app/build/outputs/apk/androidTest/release/app-release-androidTest.apk',
      build: 'cd android && bash ./gradlew :app:assembleRelease :app:assembleAndroidTest -DtestBuildType=release',
    },
  },
  devices: {
    attached: {
      type: 'android.attached',
      device: {adbName: `^${serialPattern}$`},
    },
  },
  configurations: {
    'android.attached': {device: 'attached', app: 'android'},
  },
};
