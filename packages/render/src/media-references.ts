import { unified } from 'unified';
import remarkParse from 'remark-parse';
import rehypeParse from 'rehype-parse';

// Parse only renderable media/link nodes; code examples and prose are not dependencies.
export function bodyMediaReferences(format: string, body: string): Set<string> {
  const urls = new Set<string>();
  const html = (value: string) => {
    const tree = unified().use(rehypeParse, { fragment: true }).parse(value);
    const visit = (n: any) => {
      if (n.type === 'element') {
        const fields: Record<string, string[]> = {
          img: ['src'],
          a: ['href'],
          video: ['src', 'poster'],
          audio: ['src'],
          source: ['src'],
        };
        for (const key of fields[n.tagName] || [])
          if (typeof n.properties?.[key] === 'string')
            urls.add(n.properties[key]);
      }
      for (const c of n.children || []) visit(c);
    };
    visit(tree);
  };
  if (format === 'html') html(body);
  else {
    const tree = unified().use(remarkParse).parse(body),
      definitions = new Map<string, string>(),
      references: string[] = [];
    const visit = (n: any) => {
      if (['image', 'link'].includes(n.type)) urls.add(n.url);
      if (n.type === 'definition') definitions.set(n.identifier, n.url);
      if (['imageReference', 'linkReference'].includes(n.type))
        references.push(n.identifier);
      if (n.type === 'html') html(n.value);
      for (const c of n.children || []) visit(c);
    };
    visit(tree);
    for (const id of references)
      if (definitions.has(id)) urls.add(definitions.get(id)!);
  }
  return urls;
}
