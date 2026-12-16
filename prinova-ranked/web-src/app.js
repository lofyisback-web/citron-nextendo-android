(function(){
"use strict";
var DIVS=[
  {n:"Bronce",  i:"🥉", c:"#cd8352", lo:0,    hi:999},
  {n:"Plata",   i:"🥈", c:"#c7d0dd", lo:1000, hi:1399},
  {n:"Oro",     i:"🥇", c:"#f5c542", lo:1400, hi:1799},
  {n:"Diamante",i:"💎", c:"#56d6ef", lo:1800, hi:2199},
  {n:"Élite",   i:"👑", c:"#c77dff", lo:2200, hi:1e9}
];
function divOf(e){for(var i=0;i<DIVS.length;i++){if(e<=DIVS[i].hi)return DIVS[i];}return DIVS[DIVS.length-1];}
function $(id){return document.getElementById(id);}
function esc(s){return String(s==null?"":s).replace(/[<>&"']/g,function(c){return{"<":"&lt;",">":"&gt;","&":"&amp;",'"':"&quot;","'":"&#39;"}[c];});}
function show(id,on){var e=$(id);if(e)e.style.display=on?"":"none";}
function badge(el,e){var d=divOf(e);el.style.background="radial-gradient(circle at 30% 30%, "+d.c+"55, "+d.c+"22)";el.textContent=d.i;}
function avatar(u){return u&&u.avatar?'<img class="av" src="'+esc(u.avatar)+'" alt="">':"";}

var S=null, authed=null, offset=0, pollT=null, dispOpen=null, lastMatchId=null, hadMatch=false, boardAt=0, busy=false;

// ---------- red ----------
function toast(msg,ok){var t=$("toast");t.textContent=msg;t.className="toast on"+(ok?" ok":"");clearTimeout(t._h);t._h=setTimeout(function(){t.className="toast";},4200);}
function api(path,body,isForm){
  var o={method:body===undefined?"GET":"POST",headers:{},credentials:"same-origin"};
  if(body!==undefined){o.headers["X-Prinova"]="1";if(isForm){o.body=body;}else{o.headers["Content-Type"]="application/json";o.body=JSON.stringify(body);}}
  return fetch(path,o).then(function(r){
    return r.json().catch(function(){return{};}).then(function(j){
      if(!r.ok){var e=new Error(j.error||("Error "+r.status));e.status=r.status;throw e;}
      return j;
    });
  });
}
function act(path,body,isForm){
  if(busy)return Promise.resolve(null);
  busy=true;
  return api(path,body,isForm).then(function(j){busy=false;poll(true);return j;})
    .catch(function(e){busy=false;toast(e.message);poll(true);return null;});
}

function poll(now){
  clearTimeout(pollT);
  api("/api/state").then(function(j){
    authed=true; var prev=S; S=j;
    offset=new Date(j.now).getTime()-Date.now();
    // ¿una partida pasó a disputa? ábrela
    if(lastMatchId&&!j.match&&!j.result){
      var d=(j.disputes||[]).filter(function(x){return x.id===lastMatchId&&x.status==="disputa";})[0];
      if(d){dispOpen=d.id;lastMatchId=null;}
    }
    var nowMatch=!!j.match;
    if(nowMatch&&!hadMatch){alertFound();if(tab()!=="jugar")location.hash="#jugar";}
    hadMatch=nowMatch;
    lastMatchId=j.match?j.match.id:(j.result?null:lastMatchId);
    render();
  }).catch(function(e){
    if(e.status===401){authed=false;S=null;render();}
  }).then(function(){
    var fast=S&&(S.queue||S.match);
    pollT=setTimeout(function(){poll(false);},fast?2000:8000);
  });
}

// ---------- aviso de rival encontrado ----------
function alertFound(){
  document.title="⚔️ ¡Rival encontrado! — Prinova";
  try{var C=window.AudioContext||window.webkitAudioContext;var ac=new C();
    [0,0.18].forEach(function(t){var o=ac.createOscillator(),g=ac.createGain();o.frequency.value=t?988:784;o.connect(g);g.connect(ac.destination);
      g.gain.setValueAtTime(0.0001,ac.currentTime+t);g.gain.exponentialRampToValueAtTime(0.25,ac.currentTime+t+0.02);g.gain.exponentialRampToValueAtTime(0.0001,ac.currentTime+t+0.16);
      o.start(ac.currentTime+t);o.stop(ac.currentTime+t+0.2);});
  }catch(e){}
  setTimeout(function(){document.title="Prinova Ranked";},8000);
}

// ---------- navegación ----------
var TABS=["jugar","clasificacion","como","equipo"];
function tab(){var h=(location.hash||"#jugar").slice(1);return TABS.indexOf(h)>=0?h:"jugar";}
function setView(v){
  ["login","home","buscando","match","result","dispute","clasificacion","como","equipo"].forEach(function(x){
    var el=$("v-"+x);if(el)el.classList.toggle("on",x===v);});
}
var lastView="",lastPending=0;
function render(){
  var t=tab();
  TABS.forEach(function(x){var a=$("nav-"+x);if(a)a.classList.toggle("on",x===t);});
  var isMod=S&&S.me&&(S.me.role==="mod"||S.me.role==="admin");
  show("nav-equipo",isMod);
  $("modCount").textContent=isMod&&S.mod_pending?String(S.mod_pending):"";
  renderWho();
  var v;
  if(t==="clasificacion")v="clasificacion";
  else if(t==="como")v="como";
  else if(t==="equipo")v=isMod?"equipo":(authed===false?"login":"home");
  else if(authed===false)v="login";
  else if(!S)v="";
  else if(S.result)v="result";
  else if(S.match)v="match";
  else if(S.queue)v="buscando";
  else if(dispOpen)v="dispute";
  else v="home";
  if(v==="equipo"&&lastView==="equipo"&&S&&S.mod_pending!==lastPending)loadMod();
  lastPending=S?S.mod_pending:0;
  if(v!==lastView){setView(v);window.scrollTo(0,0);if(v==="equipo")loadMod();if(v==="clasificacion")loadBoard(true);}
  lastView=v;
  if(!S)return;
  if(v==="home")renderHome();
  if(v==="buscando")renderSearch();
  if(v==="match")renderMatch();
  if(v==="result")renderResult();
  if(v==="dispute")renderDispute();
}
window.addEventListener("hashchange",render);

function renderWho(){
  var w=$("who");
  if(!S||!S.me){w.innerHTML="";return;}
  w.innerHTML=avatar(S.me).replace('class="av"','')+'<span>'+esc(S.me.discord||"")+'</span><button id="logout">Salir</button>';
  $("logout").onclick=function(){api("/auth/logout",{}).catch(function(){}).then(function(){location.reload();});};
}

// ---------- inicio ----------
function renderHome(){
  var me=S.me,d=divOf(me.elo);
  if(!$("nameBox").classList.contains("on"))$("me-name").textContent=me.name;
  $("me-div").textContent=d.n;$("me-div").style.color=d.c;
  $("me-elo").textContent=me.elo;
  badge($("me-badge"),me.elo);
  var span=(d.hi>=1e9)?(me.elo-d.lo+200):(d.hi-d.lo+1);
  $("me-bar").style.width=Math.max(2,Math.min(100,Math.round((me.elo-d.lo)/span*100)))+"%";
  $("bar-from").textContent=d.i+" "+d.n;
  var nx=DIVS[DIVS.indexOf(d)+1];
  $("bar-to").textContent=nx?(nx.i+" "+nx.lo+" pts"):"Cima 👑";
  $("me-w").textContent=me.wins;$("me-l").textContent=me.losses;
  var tot=me.wins+me.losses;$("me-wr").textContent=tot?Math.round(me.wins/tot*100)+"%":"—";
  var sb=$("strikeBox"),st=me.strikes||0;
  sb.classList.toggle("on",st>0);
  sb.classList.toggle("on",st>0||!!S.banned);
  sb.innerHTML=S.ban_reason?"⛔ <b>Baneado de ranked.</b> Motivo: "+esc(S.ban_reason)+". Habla con el equipo de Prinova."
    :S.banned?"⛔ <b>Suspendido de ranked</b> (3 strikes por reportar resultados falsos). Habla con el equipo de Prinova."
    :"⚠️ Strikes: <b>"+st+"/"+S.max_strikes+"</b> — el equipo te pilló reportando un resultado falso. Con "+S.max_strikes+" quedas fuera de ranked.";
  $("searchBtn").disabled=!!S.banned;
  // disputas
  var L=S.disputes||[];
  show("myDisputes",L.length>0);
  $("dispList").innerHTML=L.map(function(x){
    var open=x.status==="disputa";
    var lbl=open?(x.my_appeals?"Apelada · en revisión":"Apelar"):(x.status==="anulada"?"Anulada":((x.delta>=0?"+":"")+x.delta+" pts"));
    return '<div class="drow" data-id="'+esc(x.id)+'"><span class="chip '+(open?"disputa":"resuelta")+'">'+(open?"Disputa":"Resuelta")+'</span>'+
      '<span>vs <b>'+esc(x.opp.name)+'</b> · #'+esc(x.id)+'</span><span class="dr">'+lbl+' ›</span></div>';
  }).join("");
  loadBoard(false);
}
$("dispList").addEventListener("click",function(e){var r=e.target.closest(".drow");if(!r)return;dispOpen=r.dataset.id;render();});
$("searchBtn").addEventListener("click",function(){act("/api/queue/join",{});});
$("editName").addEventListener("click",function(){var b=$("nameBox");b.classList.toggle("on");$("nameInput").value=S.me.name;$("nameInput").focus();});
$("saveName").addEventListener("click",function(){act("/api/name",{name:$("nameInput").value}).then(function(j){if(j){$("nameBox").classList.remove("on");toast("Nombre guardado",true);}});});
$("nameInput").addEventListener("keydown",function(e){if(e.key==="Enter")$("saveName").click();});

function boardRow(p,pos){
  var d=divOf(p.elo),mine=S&&S.me&&p.id===S.me.id;
  return '<div class="row'+(mine?' me':'')+'"><div class="pos">'+pos+'</div>'+
    '<div><div class="pn">'+avatar(p)+esc(p.name)+(mine?' (tú)':'')+'</div><div class="pd">'+d.i+' '+d.n+' · '+p.wins+'V '+p.losses+'D</div></div>'+
    '<div class="pe">'+p.elo+'</div></div>';
}
function loadBoard(force){
  if(!force&&Date.now()-boardAt<15000)return;
  boardAt=Date.now();
  api("/api/leaderboard").then(function(j){
    var L=j.players||[];
    var empty='<div class="note">Todavía nadie ha jugado ranked. ¡Sé el primero!</div>';
    $("miniBoard").innerHTML=L.length?L.slice(0,5).map(function(p,i){return boardRow(p,i+1);}).join(""):empty;
    $("fullBoard").innerHTML=L.length?L.map(function(p,i){return boardRow(p,i+1);}).join(""):empty;
  }).catch(function(){});
}

// ---------- buscando ----------
function renderSearch(){
  var q=S.queue,e=S.me.elo,t=q.tol;
  $("tolTxt").textContent=t>=100000?"Buscando a cualquier rival disponible":("Rivales entre "+Math.max(0,e-t)+" y "+(e+t)+" pts");
  $("timTxt").textContent=q.wait_s+" s · "+q.players+" en cola";
}
$("cancelBtn").addEventListener("click",function(){act("/api/queue/leave",{});});

// ---------- partida ----------
function left(deadline){
  if(!deadline)return "";
  var ms=new Date(deadline).getTime()-(Date.now()+offset);
  if(ms<0)ms=0;
  var s=Math.floor(ms/1000),h=Math.floor(s/3600),m=Math.floor(s%3600/60),ss=s%60;
  return h?(h+" h "+m+" min"):(m+":"+(ss<10?"0":"")+ss);
}
var fixingArena=false;
function renderMatch(){
  var m=S.match,me=S.me;
  badge($("mt-mb"),me.elo);$("mt-mn").textContent=me.name;$("mt-me").textContent=me.elo+" pts";
  badge($("mt-ob"),m.opp.elo);$("mt-on").textContent=m.opp.name;$("mt-oe").textContent=m.opp.elo+" pts";
  var waiting=m.status==="esperando_arena",playing=m.status==="jugando";
  show("mHostArena",(waiting&&m.i_host)||(playing&&m.i_host&&fixingArena));
  show("mGuestWait",waiting&&!m.i_host);
  $("mHostName").textContent=m.opp.name;
  show("mArena",playing);
  if(playing){
    $("mArenaId").textContent=m.arena;
    $("mArenaLbl").textContent=m.i_host?"Tu arena":"Entra en la arena de "+m.opp.name;
    $("mArenaHint").innerHTML=m.i_host?(esc(m.opp.name)+" ya ve este ID. Espera a que entre. <button class=\"pen\" id=\"fixArena\">¿Te equivocaste? Corregir</button>")
      :"Smash → Online → Battle Arenas → <b>Buscar arena por ID</b> → escribe <b>"+esc(m.arena)+"</b>";
    var fa=$("fixArena");if(fa)fa.onclick=function(){fixingArena=true;renderMatch();};
  }
  var mine=m.my_report;
  show("mReport",playing&&mine==null);
  if(playing&&mine==null&&m.opp_reported)$("mReport").querySelector(".rq").textContent=m.opp.name+" ya reportó. Te toca: ¿cómo quedó?";
  else $("mReport").querySelector(".rq").textContent="Cuando terminen: ¿cómo quedó?";
  var wr=$("mWaitRep");wr.classList.toggle("on",playing&&mine!=null);
  if(playing&&mine!=null)$("mWaitTxt").textContent="Reportaste: "+(mine?"🏆 Gané":"💀 Perdí")+". Esperando a que "+m.opp.name+" reporte…";
  var dl="";
  if(waiting)dl="Si la arena no está creada en "+left(m.deadline)+", la partida se cancela sin puntos.";
  else if(playing&&m.deadline)dl=(mine!=null?"Si "+m.opp.name+" no reporta en ":"Tienes ")+left(m.deadline)+(mine!=null?", se acepta tu resultado.":" para reportar o se acepta lo que dijo "+m.opp.name+".");
  $("mDeadline").textContent=dl;
  show("mCancel",waiting);
}
setInterval(function(){if(lastView==="match"&&S&&S.match)renderMatch();if(lastView==="dispute")renderDispute();},1000);
$("arenaBtn").addEventListener("click",function(){
  act("/api/match/arena",{arena:$("arenaInput").value}).then(function(j){if(j){fixingArena=false;$("arenaInput").value="";}});
});
$("arenaInput").addEventListener("keydown",function(e){if(e.key==="Enter")$("arenaBtn").click();});
$("copyCode").addEventListener("click",function(){
  var b=this,c=$("mArenaId").textContent;
  if(navigator.clipboard)navigator.clipboard.writeText(c).then(function(){b.textContent="¡Copiado!";setTimeout(function(){b.textContent="Copiar";},1200);}).catch(function(){});
});
var cancelArm=0;
$("mCancel").addEventListener("click",function(){
  if(Date.now()-cancelArm>4000){cancelArm=Date.now();this.textContent="¿Seguro? Pulsa otra vez";var b=this;setTimeout(function(){b.textContent="Cancelar partida";},4000);return;}
  act("/api/match/cancel",{});
});
function report(win){
  var b=win?$("btnWin"):$("btnLose");
  if(b.dataset.arm!=="1"){ // confirmación en dos pasos, sin ventanas emergentes
    [$("btnWin"),$("btnLose")].forEach(function(x){x.dataset.arm="";x.textContent=x.id==="btnWin"?"🏆 Gané":"💀 Perdí";});
    b.dataset.arm="1";b.textContent=(win?"🏆 Gané":"💀 Perdí")+" — ¿confirmar?";
    setTimeout(function(){b.dataset.arm="";b.textContent=win?"🏆 Gané":"💀 Perdí";},4000);return;
  }
  b.dataset.arm="";b.textContent=win?"🏆 Gané":"💀 Perdí";
  act("/api/match/report",{win:win});
}
$("btnWin").addEventListener("click",function(){report(true);});
$("btnLose").addEventListener("click",function(){report(false);});

// ---------- resultado ----------
var HOW={acuerdo:"Los dos reportaron lo mismo.",equipo:"Decidido por el equipo de Prinova.",
  sin_arena:"El host no creó la arena a tiempo.",cancelada:"Se canceló antes de jugar.",
  sin_apelacion:"Hubo disputa y nadie apeló en 24 horas.",sin_reporte:"Nadie reportó el resultado."};
function renderResult(){
  var r=S.result,me=S.me,dEl=$("resDelta");
  show("resSanc",false);
  if(r.status==="terminada"){
    $("resEm").textContent=r.won?"🏆":"💀";
    $("resTitle").textContent=(r.won?"¡Victoria!":"Derrota")+" vs "+r.opp.name;
    dEl.textContent=(r.delta>=0?"+":"")+r.delta;dEl.className="delta "+(r.delta>=0?"up":"down");show("resDelta",true);
    var how=r.how==="tiempo"?(r.my_report!=null?r.opp.name+" no reportó a tiempo: se aceptó tu resultado.":"No reportaste a tiempo: se aceptó lo que dijo "+r.opp.name+"."):(HOW[r.how]||"");
    var before=me.elo-r.delta,up=r.won&&divOf(me.elo)!==divOf(before)?"<br><b style=\"color:var(--gold)\">¡Subiste a "+divOf(me.elo).i+" "+divOf(me.elo).n+"! 🎉</b>":"";
    $("resSub").innerHTML="Ahora tienes <b>"+me.elo+"</b> pts. "+esc(how)+up;
    if(r.sanction_me){show("resSanc",true);$("resSanc").innerHTML="⚠️ El equipo decidió que reportaste un resultado falso: −25 pts extra y 1 strike ("+me.strikes+"/"+S.max_strikes+").";}
  }else{
    $("resEm").textContent=r.status==="cancelada"?"🚫":"⚖️";
    $("resTitle").textContent=(r.status==="cancelada"?"Partida cancelada":"Partida anulada")+" vs "+r.opp.name;
    show("resDelta",false);
    $("resSub").textContent="Nadie gana ni pierde puntos. "+(HOW[r.how]||(r.how==="equipo"?"El equipo la anuló.":""));
  }
}
$("resOk").addEventListener("click",function(){var r=S&&S.result;if(!r)return;act("/api/match/ack",{id:r.id});});

// ---------- disputa ----------
function renderDispute(){
  var d=(S.disputes||[]).filter(function(x){return x.id===dispOpen;})[0];
  if(!d){dispOpen=null;render();return;}
  var open=d.status==="disputa";
  var chip=$("dChip");chip.className="chip "+(open?"disputa":"resuelta");chip.textContent=open?(d.my_appeals?"En revisión":"En disputa"):"Resuelta";
  $("dId").textContent="#"+d.id+" · arena "+(d.arena||"—");
  $("dSub").innerHTML=open?"Los dos reportaron resultados que no cuadran. <b>Nadie gana ni pierde puntos</b> hasta que el equipo de Prinova lo revise. Puedes seguir jugando otras partidas.":"";
  $("dOpp").textContent=d.opp.name;
  var mine=d.my_report;
  $("dMeClaim").textContent=mine?"🏆 Gané":"💀 Perdí";
  $("dOppClaim").textContent=mine?"🏆 Que ganó él":"💀 Que perdió él";
  show("appealForm",open&&d.my_appeals<3);
  $("dDeadline").textContent=open?("Puedes apelar hasta 3 veces. "+(d.my_appeals?"":"Si nadie apela en "+left(d.deadline)+", la partida se anula.")):"";
  var ok=$("appealOk");
  if(open&&d.my_appeals){ok.style.display="block";ok.innerHTML="✅ <b>Enviaste "+d.my_appeals+" apelación"+(d.my_appeals>1?"es":"")+".</b> El equipo de Prinova revisará las pruebas de los dos y decidirá. Te avisaremos aquí.";}
  else if(!open){ok.style.display="block";
    ok.innerHTML="⚖️ <b>Decisión del equipo:</b> "+(d.status==="anulada"?"partida anulada, nadie gana ni pierde puntos.":(d.won?"ganaste tú":"ganó "+esc(d.opp.name))+" · "+(d.delta>=0?"+":"")+d.delta+" pts")+
      (d.sanction_me?"<br>⚠️ Se te aplicó un strike y −25 pts por reportar un resultado falso.":"");}
  else ok.style.display="none";
}
$("evFile").addEventListener("change",function(){
  var f=this.files&&this.files[0],pv=$("evPrev");
  if(!f){pv.style.display="none";return;}
  if(f.size>6*1024*1024){toast("La captura pesa más de 6 MB. Prueba con un recorte o JPG.");this.value="";pv.style.display="none";return;}
  var u=URL.createObjectURL(f);pv.src=u;pv.style.display="block";
});
$("sendAppeal").addEventListener("click",function(){
  var fd=new FormData();
  fd.append("match_id",dispOpen);fd.append("link",$("evLink").value);fd.append("note",$("evNote").value);
  var f=$("evFile").files[0];if(f)fd.append("image",f);
  act("/api/appeal",fd,true).then(function(j){if(j){toast("Apelación enviada al equipo",true);$("evFile").value="";$("evLink").value="";$("evNote").value="";$("evPrev").style.display="none";}});
});
$("dBack").addEventListener("click",function(){dispOpen=null;render();});

// ---------- panel del equipo ----------
var MOD={open:[],closed:[]},USERS=[];
function loadMod(){
  api("/api/mod/disputes").then(function(j){MOD=j;renderMod();}).catch(function(e){toast(e.message);});
  if(S&&S.me.role==="admin")api("/api/admin/users").then(function(j){USERS=j.users||[];LOGS=j.log||[];renderUsers();}).catch(function(){});
  show("adminWrap",S&&S.me.role==="admin");
}
function pname(p){return avatar(p)+'<b>'+esc(p.name)+'</b> <span class="fine">@'+esc(p.discord||"?")+' · '+p.elo+' pts'+(p.strikes?' · ⚠️'+p.strikes:'')+'</span>';}
function claim(r){return r==null?"—":(r?"🏆 Dice que ganó":"💀 Dice que perdió");}
function evs(list,uid){
  var L=(list||[]).filter(function(a){return a.user_id===uid;});
  if(!L.length)return '<div class="ev"><i>Sin pruebas</i></div>';
  return L.map(function(a){
    var h='<div class="ev">';
    if(a.image)h+='<a href="'+esc(a.image)+'" target="_blank" rel="noopener"><img src="'+esc(a.image)+'" alt="Captura"></a>';
    if(a.link)h+='<div>🎬 <a href="'+esc(a.link)+'" target="_blank" rel="noopener noreferrer">'+esc(a.link)+'</a></div>';
    if(a.note)h+='<div>“'+esc(a.note)+'”</div>';
    return h+'</div>';
  }).join("");
}
function renderMod(){
  var O=MOD.open||[];
  $("modList").innerHTML=O.length?O.map(function(d){
    return '<div class="card modc" data-id="'+esc(d.id)+'">'+
      '<div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap"><span class="chip '+((d.appeals||[]).length?"revision":"disputa")+'">'+((d.appeals||[]).length?"Apelada":"Sin apelar")+'</span>'+
      '<b>Partida #'+esc(d.id)+'</b><span class="fine">arena '+esc(d.arena||"—")+' · se anula sola en '+left(d.deadline)+' si nadie apela</span></div>'+
      '<div class="claims">'+
        '<div class="claim"><small>'+pname(d.p1)+'</small><b>'+claim(d.r1)+'</b>'+evs(d.appeals,d.p1.id)+'</div>'+
        '<div class="claim"><small>'+pname(d.p2)+'</small><b>'+claim(d.r2)+'</b>'+evs(d.appeals,d.p2.id)+'</div>'+
      '</div>'+
      '<div class="acts">'+
        '<button class="g" data-w="p1">Gana '+esc(d.p1.name)+'</button>'+
        '<button class="g" data-w="p2">Gana '+esc(d.p2.name)+'</button>'+
        '<button data-w="void">Anular partida</button>'+
      '</div>'+
      '<label class="sanc"><input type="checkbox" class="sx" checked> Sancionar a quien mintió (derrota + −25 pts + 1 strike)</label>'+
    '</div>';
  }).join(""):'<div class="card modc" style="text-align:center;color:var(--mut)">No hay disputas pendientes 🎉</div>';
  var C=MOD.closed||[];
  show("modDoneWrap",C.length>0);
  $("modDone").innerHTML=C.map(function(d){
    var w=d.status==="anulada"?"Anulada":"Ganó "+esc(d.winner===d.p1.id?d.p1.name:d.p2.name);
    var liar=d.sanctioned?" · strike a "+esc(d.liar===d.p1.id?d.p1.name:d.p2.name):"";
    var by=d.resolved_by?" · por "+esc(d.resolved_by):(d.how==="sin_apelacion"?" · nadie apeló":"");
    return '<div class="row"><div class="pos">#</div><div><div class="pn">'+esc(d.id)+' · '+esc(d.p1.name)+' vs '+esc(d.p2.name)+'</div><div class="pd">'+w+liar+by+'</div></div></div>';
  }).join("");
}
$("modList").addEventListener("click",function(e){
  var b=e.target.closest("button[data-w]");if(!b)return;
  if(b.dataset.arm!=="1"){b.dataset.arm="1";var t=b.textContent;b.textContent="¿Confirmar? "+t;setTimeout(function(){b.dataset.arm="";b.textContent=t;},4000);return;}
  var c=b.closest(".modc");
  act("/api/mod/resolve",{id:c.dataset.id,winner:b.dataset.w,sanction:c.querySelector(".sx").checked}).then(function(j){if(j){toast("Disputa resuelta",true);loadMod();}});
});
var LOGS=[],openUser=null;
function renderUsers(){
  var f=($("userFilter").value||"").toLowerCase();
  $("userList").innerHTML=USERS.filter(function(u){return !f||u.name.toLowerCase().indexOf(f)>=0||(u.discord||"").toLowerCase().indexOf(f)>=0;}).slice(0,100).map(function(u){
    var tags=(u.role==="admin"?"👑 admin":u.role==="mod"?"🛡️ mod":"")+(u.ban?' <span style="color:var(--hot)">⛔ baneado</span>':"");
    var h='<div class="urow" data-u="'+u.id+'">'+pname(u)+' <span class="fine">'+tags+'</span><span class="ub"><button data-a="edit">'+(openUser===u.id?"Cerrar":"Gestionar")+'</button></span></div>';
    if(openUser===u.id){
      var adm=u.role==="admin";
      h+='<div class="ued" data-u="'+u.id+'">'+
        '<div class="ef"><label>Puntos</label><input type="number" min="0" max="5000" class="e-elo" value="'+u.elo+'"><button data-a="elo">Guardar puntos</button></div>'+
        '<div class="ef"><label>Strikes</label><button data-a="s-">−</button><b class="sv">'+(u.strikes||0)+'</b><button data-a="s+">+</button><span class="fine">con '+(S?S.max_strikes:3)+' no puede jugar ranked</span></div>'+
        (adm?'':'<div class="ef"><label>Rol</label><button data-a="role">'+(u.role==="mod"?"Quitar moderador":"Hacer moderador")+'</button></div>')+
        (adm?'':(u.ban?'<div class="ef"><label>Baneado</label><span class="fine">'+esc(u.ban)+'</span><button data-a="unban">Desbanear</button></div>'
          :'<div class="ef"><label>Banear</label><input type="text" class="e-ban" maxlength="120" placeholder="Motivo (lo verá el jugador)"><button data-a="ban" class="danger">Banear</button></div>'))+
      '</div>';
    }
    return h;
  }).join("");
  $("adminLog").innerHTML=LOGS.length?LOGS.map(function(l){
    return '<div class="lrow"><span class="fine">'+new Date(l.when).toLocaleString()+'</span> <b>'+esc(l.by)+'</b> → '+esc(l.target)+': '+esc(l.what)+'</div>';
  }).join(""):'<div class="fine">Todavía no hay cambios.</div>';
}
$("userFilter").addEventListener("input",renderUsers);
$("userList").addEventListener("click",function(e){
  var b=e.target.closest("button[data-a]");if(!b)return;
  var row=b.closest("[data-u]"),id=+row.dataset.u,u=USERS.filter(function(x){return x.id===id;})[0];if(!u)return;
  var a=b.dataset.a,body={id:id};
  if(a==="edit"){openUser=openUser===id?null:id;renderUsers();return;}
  if(a==="elo"){body.elo=parseInt(row.querySelector(".e-elo").value,10);if(isNaN(body.elo)){toast("Pon un número");return;}}
  if(a==="s-")body.strikes=Math.max(0,(u.strikes||0)-1);
  if(a==="s+")body.strikes=(u.strikes||0)+1;
  if(a==="role")body.role=u.role==="mod"?"player":"mod";
  if(a==="unban")body.ban="";
  if(a==="ban"){
    var why=row.querySelector(".e-ban").value.trim();
    if(!why){toast("Escribe el motivo del baneo");return;}
    if(b.dataset.arm!=="1"){b.dataset.arm="1";b.textContent="¿Seguro? Pulsa otra vez";setTimeout(function(){b.dataset.arm="";b.textContent="Banear";},4000);return;}
    body.ban=why;
  }
  act("/api/admin/user",body).then(function(j){if(j){toast("Hecho",true);loadMod();}});
});

render();
poll(true);
})();
