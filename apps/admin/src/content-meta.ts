import type { ContentInput } from '../../../packages/contracts/src/index';
export const contentMeta: Record<
  ContentInput['kind'],
  {
    section: string;
    title: string;
    create: string;
    singular: string;
    prefix: string;
    plugin?: 'links' | 'moments' | 'photos';
  }
> = {
  post: {
    section: 'posts',
    title: '文章',
    create: '写文章',
    singular: '文章',
    prefix: 'archives',
  },
  page: {
    section: 'pages',
    title: '独立页面',
    create: '新建页面',
    singular: '页面',
    prefix: 'pages',
  },
  link: {
    section: 'links',
    title: '友链',
    create: '添加友链',
    singular: '友链',
    prefix: 'links',
    plugin: 'links',
  },
  moment: {
    section: 'moments',
    title: '瞬间',
    create: '记录瞬间',
    singular: '瞬间',
    prefix: 'moments',
    plugin: 'moments',
  },
  album: {
    section: 'albums',
    title: '相册',
    create: '创建相册',
    singular: '相册',
    prefix: 'photos',
    plugin: 'photos',
  },
};
