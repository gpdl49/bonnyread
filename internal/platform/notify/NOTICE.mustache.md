# Third-party notice: Mustache template engine

Bonnyread renders notification templates (`internal/platform/notify/templates.go`) with
[`github.com/cbroglie/mustache`](https://github.com/cbroglie/mustache), version
v1.4.2, linked into the `bonnyread` binary. It is distributed under the MIT
licence, which is compatible with Bonnyread's AGPL-3.0 licence. The licence
text below is copied unchanged from the module's `LICENSE` file at v1.4.2.

Bonnyread uses only the library: partials (file reads) are disabled and the
template context is plain data (D26, `docs/spec/12-platform.md` PLT-154).

```
Copyright (c) 2009 Michael Hoisie

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
```
