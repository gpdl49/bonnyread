import adapter from '@sveltejs/adapter-static';

export default {
  kit: {
    adapter: adapter({ fallback: 'index.html' }),
    paths: { base: process.env.BONNYREAD_WEB_BUILD_BASE ?? '' }
  }
};
