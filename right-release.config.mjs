const team = "6KLGD3LLKF";

export default {
  schema: 1,
  app: "sellright",
  // The only right-release target is the iOS admin app, so the release version is its MARKETING_VERSION
  // (ios/project.yml); keep the two in step. The server packages deploy through their own scripts.
  version: "0.2.1",
  packageManager: "pnpm",
  deps: { workdirs: [".", "packages/admin"] },
  // Everything the iOS archive reads: the XcodeGen spec, sources, widget, shared code and assets live under ios/.
  buildInputs: { include: ["ios/**", "right-release.config.mjs"], required: ["ios/project.yml", "right-release.config.mjs"] },
  // The iOS admin app is Swift only: no Cargo manifest, so the release feature closure has nothing to resolve.
  // Its environment reads are inventoried in switches.json (the iOS source walk covers ios/).
  releaseSwitches: { rust: false },
  // No hosted workflow releases the iOS app (ios.yml only runs its unit tests): it builds, signs and uploads only
  // through right-release on the Mac. right-release refuses any of them that reaches a secret but GITHUB_TOKEN, runs
  // release machinery or names the IPA or archive (@rightkit/release hosted-workflow-policy.mjs).
  hostedWorkflows: {
    policy: "declared-unrelated",
    files: {
      "ci.yml": "Web and server CI on every pull request: lint, types, engine, admin, storefront and browser tests, and a rehearsal of the server installer on clean machines with a signature key made for the run",
      "ios.yml": "Unit tests of the iOS app on a simulator, without signing: builds no release",
      "release.yml": {
        reason: "Server releases from v* tags: builds, signs, rehearses and publishes the engine and storefront archives on GitHub Releases and the Docker images on ghcr.io with GITHUB_TOKEN; touches nothing under ios/",
        idToken: "cosign keyless signing of SHA256SUMS and of the images",
      },
    },
  },
  targets: {
    ios: {
      // Shared iOS recipe (bogusyogi/rightkit#349, rightkit docs/IOS-PACKAGE-RECIPE.md). Archive/export need the GUI session on the Mac.
      signed: true,
      signingContract: "ios-xcodebuild-archive-automatic-v1",
      iosPackage: {
        project: "ios/SellRightAdmin.xcodeproj",
        projectSpec: "ios/project.yml",
        scheme: "SellRightAdmin",
        configuration: "Release",
        teamId: team,
        bundleId: "app.sellright.ios.admin",
        exportMethod: "app-store-connect",
        signing: "automatic",
        buildNumber: "date",
        cleanup: { derivedData: true },
        checks: { plist: { ITSAppUsesNonExemptEncryption: false } },
        archive: "build/ios/SellRightAdmin.xcarchive",
        ipa: "build/ios/export/SellRightAdmin.ipa",
      },
      artifacts: ["build/ios/export/SellRightAdmin.ipa"],
      // TestFlight: the app id is looked up from the bundle id with the shared Keychain key.
      distribution: { provider: "app-store-connect", bundleId: "app.sellright.ios.admin", track: "testflight", groups: ["Internal"] },
    },
  },
};
