/* One URL per workspace section, including individual settings panels. */
(function(root) {
  const paths = {employee:'/requests',operator:'/tickets',analytics:'/analytics',optimization:'/optimization',admin:'/administration',notifications:'/notifications', 'workflow-tasks':'/tasks','process-analytics':'/analytics/processes',reports:'/reports',workflows:'/settings/workflows',assets:'/settings/assets',governance:'/settings/governance',structure:'/settings/structure',platform:'/settings/organization','knowledge-review':'/settings/knowledge',channels:'/settings/api-check','one-c':'/settings/1c'};
  paths['digital-twin']='/digital-twin'; paths.incidents='/incidents'; paths['ai-analyst']='/analytics/assistant';
  const panels = ['connections','communication','import','preview','evaluation','shadow','widget','api'];
  const entries = Object.entries(paths).map(([tab,path])=>({tab,path})).concat(panels.map(panel=>({tab:'builder',panel,path:`/settings/${panel}`})));
  const aliases = {
    '/analytics/overview': '/analytics',
    '/analytics/roi': '/analytics',
    '/analytics/optimization': '/optimization',
    '/analytics/digital-twin': '/digital-twin',
    '/analytics/reports': '/reports',
    '/knowledge': '/settings/knowledge',
    '/knowledge/import': '/settings/import',
    '/settings/org/profile': '/settings/organization',
    '/settings/org/structure': '/settings/structure',
    '/settings/org/team': '/administration',
    '/settings/org/assets': '/settings/assets',
    '/settings/service/governance': '/settings/governance',
    '/settings/service/sla': '/settings/governance',
    '/settings/service/workflows': '/settings/workflows',
    '/settings/ai/communication': '/settings/communication',
    '/settings/ai/preview': '/settings/preview',
    '/settings/ai/evaluation': '/settings/evaluation',
    '/settings/ai/shadow': '/settings/shadow',
    '/settings/integrations/channels': '/settings/connections',
    '/settings/integrations/widget': '/settings/widget',
    '/settings/integrations/api': '/settings/api',
    '/settings/integrations/1c': '/settings/1c',
    '/settings/integrations/api-check': '/settings/api-check'
  };
  const api = {
    entries,
    aliases,
    path(tab,panel) { return entries.find(x=>x.tab===tab && (tab!=='builder'||x.panel===(panel||'connections')))?.path; },
    match(path) { const clean=path.replace(/\/$/,''); const canonical=aliases[clean]||clean; return entries.find(x=>x.path===canonical); }
  };
  if(typeof module!=='undefined') module.exports=api;
  else root.FlowOpsRoutes=api;
})(globalThis);
