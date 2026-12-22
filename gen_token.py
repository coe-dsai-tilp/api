import json, base64, urllib.request, urllib.parse, urllib.error
import time

KC = 'http://localhost:8081'
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

def call(method, path, body=None, token=None, form=False):
    data=None; headers={}
    if body is not None:
        if form: data=urllib.parse.urlencode(body).encode(); headers['Content-Type']='application/x-www-form-urlencoded'
        else: data=json.dumps(body).encode(); headers['Content-Type']='application/json'
    if token: headers['Authorization']='Bearer '+token
    req=urllib.request.Request(KC+path, method=method, data=data, headers=headers)
    try:
        with opener.open(req) as r: return r.status, r.read().decode()
    except urllib.error.HTTPError as e: return e.code, e.read().decode()

st, tok_str = call('POST', '/realms/commons/protocol/openid-connect/token',
    {'grant_type':'password','client_id':'commons-web','username':'testuser','password':'testpass123','scope':'openid'}, form=True)
tok = json.loads(tok_str)
payload = tok['access_token'].split('.')[1]
payload += '=' * (-len(payload) % 4)
claims = json.loads(base64.urlsafe_b64decode(payload))
print('iat:', claims.get('iat'), 'exp:', claims.get('exp'), 'time now:', int(time.time()))
print('Token claims:', json.dumps(claims, indent=2)[:200])

with open('C:/Users/Sahil goyal/AppData/Local/Temp/opencode/kc_token_immediate.txt', 'w') as f:
    f.write(tok['access_token'])
print('Token saved')
