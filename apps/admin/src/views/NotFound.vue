<template>
  <header class="page-header">
    <div>
      <RouterLink class="back-link" to="/posts">← 文章</RouterLink>
      <h1>页面不存在</h1>
    </div>
  </header>
  <p class="notice">
    这个地址在工作台里没有对应页面，可能来自旧的书签或过期的链接。<RouterLink
      to="/posts"
      >返回文章列表</RouterLink
    >，或从左侧导航继续其它工作。
  </p>
</template>
