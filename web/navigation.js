/* The mobile menu uses the same permission-filtered navigation as desktop. */
(() => {
  const init=()=>{
    const shell=document.querySelector('main.shell'),nav=document.querySelector('.tabs'),toggle=document.querySelector('#mobile-nav-toggle');
    if(!shell||!nav||!toggle)return;
    const close=(focus=false)=>{shell.classList.remove('nav-open');toggle.setAttribute('aria-expanded','false');if(focus)toggle.focus();};
    const label=()=>{const current=nav.querySelector('.tab[aria-current="page"]');const text=current?.childNodes[0]?.textContent?.trim();toggle.querySelector('span').textContent=text?`Разделы: ${text}`:'Разделы приложения';};
    toggle.addEventListener('click',()=>{const open=shell.classList.toggle('nav-open');toggle.setAttribute('aria-expanded',String(open));if(open)nav.querySelector('.tab[aria-current="page"]')?.focus();});
    nav.addEventListener('click',event=>{if(event.target.closest('.tab')){close();label();if(innerWidth<=900)document.querySelector('.view.active h1')?.focus({preventScroll:true});}});
    document.addEventListener('keydown',event=>{if(event.key==='Escape'&&shell.classList.contains('nav-open')){close(true);event.preventDefault();}});
    new MutationObserver(label).observe(nav,{attributes:true,subtree:true,attributeFilter:['aria-current','hidden']});
    document.querySelectorAll('.view h1').forEach(h=>h.tabIndex=-1);
    label();
  };
  if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',init);else init();
})();
