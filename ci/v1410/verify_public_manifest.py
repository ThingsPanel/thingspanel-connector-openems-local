"""Anonymous GHCR index and both child digest verification, no credential output."""
import hashlib, json, urllib.parse, urllib.request

repo = 'thingspanel/thingspanel-connector-openems-local'
index_pin = 'sha256:a13e0bdc0e29e71e3bbb4f93fa89995a8d755f0fac65edb12f6588c5377cd2da'
expected = {
    'amd64': ('sha256:0e9bac2d181cb7b1df7cbcc4c1dd5a31f1bd695230c9af464a565bc79d1edd4c','sha256:229cb6a47f431c864a45ded78de4180b962595a2f4339b6f3400aecacfecfbff'),
    'arm64': ('sha256:b15a1766367b3aca8f6bd020fa193a76ff52035cbb77b9dabc7d7e5fd83ad6bb','sha256:bb2a06d1c2d97106d80be67146c508ac635a624976ae409ec90b44fe3be338b7'),
}
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args,**kwargs):
        raise ValueError('unexpected registry redirect')
opener=urllib.request.build_opener(NoRedirect)
query=urllib.parse.urlencode({'service':'ghcr.io','scope':'repository:'+repo+':pull'})
with opener.open('https://ghcr.io/token?'+query,timeout=30) as response:
    token=json.load(response)['token']
def manifest(digest):
    request=urllib.request.Request(f'https://ghcr.io/v2/{repo}/manifests/{digest}',headers={
        'Authorization':'Bearer '+token,
        'Accept': 'application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json',
    })
    with opener.open(request,timeout=30) as response: content=response.read()
    assert 'sha256:'+hashlib.sha256(content).hexdigest()==digest
    return json.loads(content)
index=manifest(index_pin)
for arch,(child,config) in expected.items():
    match=[m for m in index['manifests'] if m.get('platform',{}).get('architecture')==arch and m.get('platform',{}).get('os')=='linux']
    assert len(match)==1 and match[0]['digest']==child
    assert manifest(child)['config']['digest']==config
    print('PASS public linux/'+arch+' child manifest and config pin')
