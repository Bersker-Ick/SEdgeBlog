export function publicationPermissions(role?: string) {
  const override = role === 'owner' || role === 'admin';
  const publish = override || role === 'editor';
  return { publish, review: publish, override, manageSite: override };
}
