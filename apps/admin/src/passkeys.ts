import type { PublicKeyCredentialRequestOptionsJSON } from '@simplewebauthn/browser';
// The authoritative definition of this contract belongs in packages/contracts
// (权威契约定义在 packages/contracts，迁入时需同步). The shared package does not
// publish the passkey login route yet, so the shape is described here locally
// instead of falling back to `any`. When the contract is added, move this type
// there, re-export it for the admin workspace, and keep both definitions in sync.
export interface PasskeyAuthenticationOptions {
  challengeId: string;
  options: PublicKeyCredentialRequestOptionsJSON;
}
