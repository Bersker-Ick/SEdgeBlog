declare module '*.astro' {
  const Component: any;
  export default Component;
}
declare module 'virtual:sedge-theme' {
  export const Layout: any,
    Home: any,
    Article: any,
    Page: any,
    Listing: any,
    Archive: any,
    Taxonomy: any,
    Search: any,
    Guestbook: any,
    NotFound: any;
}
