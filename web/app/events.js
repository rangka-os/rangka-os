/* Rangka end-user app: the one event stream of the page (contract 0105 §5, 0040 §4).
 *
 * RangkaApp.events — every view that wants live updates shares one EventSource on /api/v1/events, so a page holds
 * one stream however many parts listen (a browser allows six HTTP/1.1 connections per site, shared by all its tabs).
 *
 *   on(type, fn) → off      listen to one event type (fn gets the parsed data); the stream opens with the first
 *                           listener and closes with the last
 *   state() → "live" | "connecting" | "off"
 *                           off: no stream (no EventSource, or the kernel refused it: 409 realtime_poll on a
 *                           request-only kernel, 401, an error the browser does not retry). Views poll while it is not
 *                           live.
 *   onState(fn) → off       told on every change of state()
 *   restart()               reopen (the person or the organisation changed: the stream belongs to the session)
 *   onEnd(fn) → off         told when the kernel ends the stream because its session ended or its address is no longer
 *                           allowed (`event: session_end`, contract 0114 §4); the stream stays closed until restart()
 *
 * Unit-tested in test/events.test.js with a stand-in EventSource.
 */
(function (global) {
  "use strict";

  var RA = global.RangkaApp = global.RangkaApp || {};

  function create(ES, url) {
    var subs = {}, count = 0, es = null, attached = {}, st = "off", watchers = [], enders = [], ended = false;

    function set(s) {
      if (s === st) return;
      st = s;
      watchers.slice().forEach(function (fn) { try { fn(s); } catch (e) { /* a watcher's fault stays its own */ } });
    }
    function dispatch(type) {
      return function (ev) {
        var data;
        try { data = JSON.parse(ev.data); } catch (e) { return; }
        (subs[type] || []).slice().forEach(function (fn) { try { fn(data); } catch (e) { /* idem */ } });
      };
    }
    function attach(type) {
      if (!es || attached[type]) return;
      attached[type] = true;
      es.addEventListener(type, dispatch(type));
    }
    function onSessionEnd() {
      // the session behind the stream is gone: no reconnect (it would answer 401), and the app asks to sign in again
      ended = true;
      close();
      enders.slice().forEach(function (fn) { try { fn(); } catch (e) { /* a listener's fault stays its own */ } });
    }
    function open() {
      if (es || !count || ended) return;
      if (!ES) { set("off"); return; }
      try {
        es = new ES(url, { withCredentials: true });
      } catch (e) { es = null; set("off"); return; }
      attached = {};
      set("connecting");
      es.onopen = function () { set("live"); };
      es.onerror = function () {
        // CLOSED: the browser gives up (an HTTP error such as 409 realtime_poll); CONNECTING: it retries by itself
        if (es && es.readyState === 2) { es = null; set("off"); } else set("connecting");
      };
      Object.keys(subs).forEach(function (t) { if ((subs[t] || []).length) attach(t); });
      es.addEventListener("session_end", onSessionEnd);
    }
    function close() {
      if (es) { try { es.close(); } catch (e) { /* already closed */ } }
      es = null;
      attached = {};
      set("off");
    }
    return {
      on: function (type, fn) {
        (subs[type] = subs[type] || []).push(fn);
        count++;
        if (es) attach(type); else open();
        var done = false;
        return function () {
          if (done) return;
          done = true;
          subs[type] = (subs[type] || []).filter(function (x) { return x !== fn; });
          count--;
          if (!count) close();
        };
      },
      state: function () { return st; },
      onState: function (fn) {
        watchers.push(fn);
        return function () { watchers = watchers.filter(function (x) { return x !== fn; }); };
      },
      onEnd: function (fn) {
        enders.push(fn);
        return function () { enders = enders.filter(function (x) { return x !== fn; }); };
      },
      restart: function () { close(); ended = false; open(); }
    };
  }

  RA.createEvents = create;
  RA.events = create(global.EventSource, "/api/v1/events");
})(window);
